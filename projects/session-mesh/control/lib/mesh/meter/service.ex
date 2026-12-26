defmodule Mesh.Meter.Service do
  @moduledoc """
  Admission and settlement for a service that calls the LLM provider itself.

  POST /.mesh/meter/admit reserves the estimate and returns an opaque handle.
  POST /.mesh/meter/settle ends the attempt with its cost. The node that
  admitted an attempt keeps it in its own journal. The handle names that node,
  and each other node forwards the settlement to it.

  A request with a charge_handle names the open ingress stream that caused the
  call. The tenant, user and actor to charge then come from that stream only.
  """
  alias Mesh.Meter.{Broker, ChargeToken, Mint}
  alias Mesh.{Principal, StreamProxy}

  @identity ~w(subjects actor_uid activation_id session_id trace_id)
  @admit_fields @identity ++
                  ~w(unit_kind estimated_units request_id idempotency_key cost_basis ttl_seconds
                     charge_handle)
  @basis_fields %{
    "model" => :model,
    "credential_source" => :credential_source,
    "input_tokens_est" => :input_tokens_est,
    "max_output_tokens" => :max_output_tokens
  }
  @token_fields %{
    "input_tokens" => :input_tokens,
    "output_tokens" => :output_tokens,
    "cached_tokens" => :cached_tokens,
    "reasoning_tokens" => :reasoning_tokens
  }
  @settle_fields ~w(handle attempt_id idempotency_key actual_units uncertain tokens)
  # The lease must outlast the longest provider call.
  @default_ttl 3_600
  @max_units 0x7FFFFFFFFFFFFFFF
  # A settlement can take a few ledger calls on the other node.
  @forward_ms 25_000

  @type reply :: {atom(), {pos_integer(), map()}}

  @spec admit(Principal.t(), term(), keyword()) :: reply()
  def admit(principal, request, opts) do
    with :ok <- fields(request, @admit_fields),
         {:ok, key} <- idempotency_key(request),
         {:ok, basis} <- cost_basis(request["cost_basis"]),
         {:ok, units} <- units(request["estimated_units"]),
         ttl = Map.get(request, "ttl_seconds", @default_ttl),
         {:ok, issued} <- mint(principal, request, key, units, ttl, opts),
         spec = %{
           charge_token: issued.charge_token,
           idempotency_key: key,
           unit_kind: request["unit_kind"],
           estimated_units: units,
           cost_basis: basis,
           ttl_seconds: ttl,
           scope: scope(principal, opts)
         },
         {:ok, admission} <- local(fn -> Broker.admit_attempt(spec, broker(opts)) end) do
      handle = Base.url_encode64("#{node()}/#{admission.attempt_id}", padding: false)
      {:ok, {200, Map.merge(admission, %{allowed: true, handle: handle})}}
    else
      {:error, :insufficient_funds} ->
        body = %{allowed: false, reason: :budget_exceeded, error: :insufficient_funds}
        {:insufficient_funds, {402, body}}

      {:error, reason} ->
        error(reason)
    end
  end

  @spec settle(Principal.t(), term(), keyword()) :: reply()
  def settle(principal, request, opts) do
    with :ok <- fields(request, @settle_fields),
         scope = scope(principal, opts),
         {:ok, owner, id} <- target(principal, scope, request),
         true <- Broker.in_scope?(id, scope) || {:error, :not_found},
         {:ok, outcome} <- outcome(request),
         {:ok, receipt} <- route(owner, [id, outcome, [tenant_id: principal.tenant_id]], opts) do
      {if(receipt.status == :uncertain, do: :uncertain, else: :ok), {200, receipt}}
    else
      {:error, reason} -> error(reason)
    end
  end

  defp mint(principal, request, key, units, ttl, opts) do
    claims = %{
      "request_id" => request["request_id"] || key,
      "ttl_seconds" => ttl,
      "limits" => [%{"unit_kind" => request["unit_kind"], "max_units" => units}]
    }

    if Map.has_key?(request, "charge_handle") do
      with {:ok, identity} <- stream_identity(principal, request, opts),
           do: Mint.issue(principal, Map.merge(claims, identity), opts)
    else
      # A zone that may only present handles gets no further.
      Mint.mint(principal, Map.merge(Map.take(request, @identity), claims), opts)
    end
  end

  # Every binding fails with the same answer, so a caller learns nothing about
  # the streams of other tenants and actors.
  defp stream_identity(caller, request, opts) do
    handle = request["charge_handle"]
    uid = request["actor_uid"]

    cond do
      Map.has_key?(request, "subjects") ->
        {:error, :subjects_not_allowed}

      not (is_binary(handle) and byte_size(handle) in 1..128) ->
        {:error, :malformed_charge_handle}

      true ->
        with :ok <- Mint.authorize_metering(caller, opts),
             {:ok, %{principal: user, route: route}} <-
               StreamProxy.lookup_charge_handle(handle, opts),
             true <- user.tenant_id == caller.tenant_id and route.tenant_id == caller.tenant_id,
             true <- is_binary(uid) and route.owner_actor_uid == uid,
             {:ok, atespace, actor} <- runtime_target(route[:runtime_ref]) do
          activations = [route.activation_id, request["activation_id"], uid]

          {:ok,
           %{
             "subjects" => [
               %{"kind" => "tenant", "id" => user.tenant_id},
               %{"kind" => "atespace", "id" => atespace},
               %{"kind" => "user", "id" => user_id(user.actor_id)},
               %{"kind" => "actor", "id" => actor},
               %{"kind" => "actor_uid", "id" => uid}
             ],
             "actor_uid" => uid,
             "activation_id" => Enum.find(activations, &ChargeToken.opaque_id?/1),
             "session_id" => actor,
             "trace_id" => request["trace_id"]
           }}
        else
          {:error, :forbidden} -> {:error, :forbidden}
          _ -> {:error, :invalid_charge_handle}
        end
    end
  end

  defp runtime_target(ref) when is_binary(ref) do
    with [atespace, actor] <- String.split(ref, "/"),
         true <- ChargeToken.opaque_id?(atespace) and ChargeToken.opaque_id?(actor) do
      {:ok, atespace, actor}
    else
      _ -> :error
    end
  end

  defp runtime_target(_), do: :error

  # Hash every user identity consistently so literal IDs can never collide with
  # generated digests and raw usernames stay out of meter account paths.
  defp user_id(id) do
    digest = Base.url_encode64(:crypto.hash(:sha256, id), padding: false)
    "h_" <> binary_part(digest, 0, 32)
  end

  # A caller that may only present handles has its own attempts. It cannot settle
  # an attempt of a trusted broker, and a trusted broker cannot settle its.
  defp scope(principal, opts),
    do: if(Mint.authorize(principal, opts) == :ok, do: nil, else: principal.zone)

  defp fields(request, known) when is_map(request),
    do: if(Map.keys(request) -- known == [], do: :ok, else: {:error, :unknown_field})

  defp fields(_, _), do: {:error, :invalid_request}

  defp idempotency_key(request) do
    key = request["idempotency_key"] || request["request_id"]
    if ChargeToken.opaque_id?(key), do: {:ok, key}, else: {:error, :invalid_idempotency_key}
  end

  defp units(units) when is_integer(units) and units in 1..@max_units, do: {:ok, units}
  defp units(_), do: {:error, :invalid_units}

  defp cost_basis(basis) when is_map(basis) do
    # A null field is an absent field.
    basis = Map.reject(basis, fn {_, value} -> is_nil(value) end)
    source = Map.get(basis, "credential_source", "mesh")

    cond do
      Map.keys(basis) -- Map.keys(@basis_fields) != [] -> {:error, :unknown_field}
      not model?(basis["model"]) -> {:error, :invalid_cost_basis}
      not ChargeToken.opaque_id?(source) -> {:error, :invalid_cost_basis}
      true -> {:ok, Map.new(basis, fn {key, value} -> {@basis_fields[key], value} end)}
    end
  end

  defp cost_basis(_), do: {:error, :invalid_cost_basis}

  defp model?(model),
    do: is_binary(model) and Regex.match?(~r/\A[a-zA-Z0-9_.\/:-]{1,256}\z/, model)

  defp outcome(request) do
    units = request["actual_units"]
    uncertain = Map.get(request, "uncertain") || false
    tokens = request["tokens"] || %{}

    cond do
      not is_boolean(uncertain) or not (is_nil(units) or count?(units)) ->
        {:error, :invalid_usage}

      uncertain and not is_nil(units) ->
        {:error, :invalid_usage}

      not is_map(tokens) ->
        {:error, :invalid_usage}

      Map.keys(tokens) -- Map.keys(@token_fields) != [] ->
        {:error, :unknown_field}

      not Enum.all?(Map.values(tokens), &(is_nil(&1) or count?(&1))) ->
        {:error, :invalid_usage}

      true ->
        tokens = for {key, n} <- tokens, n != nil, into: %{}, do: {@token_fields[key], n}
        {:ok, %{actual_units: units, uncertain: uncertain, tokens: tokens}}
    end
  end

  defp count?(n), do: is_integer(n) and n in 0..@max_units

  # A caller that lost the reply of an admission has only its own key. The key
  # and the tenant give the attempt ID, but not the node.
  defp target(principal, scope, request) do
    case Map.take(request, ~w(handle attempt_id idempotency_key)) do
      %{"handle" => handle} = ids when is_binary(handle) ->
        with {:ok, text} <- Base.url_decode64(handle, padding: false),
             [owner, id] <- String.split(text, "/", parts: 2),
             true <- ChargeToken.opaque_id?(id) and Map.get(ids, "attempt_id", id) == id do
          {:ok, owner, id}
        else
          _ -> {:error, :invalid_handle}
        end

      %{"attempt_id" => id} ->
        if ChargeToken.opaque_id?(id), do: {:ok, :unknown, id}, else: {:error, :invalid_attempt_id}

      %{"idempotency_key" => key} ->
        if ChargeToken.opaque_id?(key),
          do: {:ok, :unknown, Broker.attempt_id(principal.tenant_id, key, scope)},
          else: {:error, :invalid_idempotency_key}

      _ ->
        {:error, :invalid_handle}
    end
  end

  # Match the owner against the connected nodes. A handle never makes an atom,
  # and it cannot name a node outside the cluster.
  defp route(:unknown, args, opts) do
    with {:error, :not_found} <- settle_here(args, opts), do: search(args, opts)
  end

  defp route(owner, args, opts) do
    if owner == Atom.to_string(node()) do
      settle_here(args, opts)
    else
      case Enum.find(Node.list(), &(Atom.to_string(&1) == owner)) do
        nil -> {:error, :owner_unavailable}
        peer -> forward(peer, args, opts)
      end
    end
  end

  defp settle_here([id, outcome, options], opts),
    do: local(fn -> Broker.settle_attempt(id, outcome, broker(opts) ++ options) end)

  defp forward(peer, args, opts) do
    :erpc.call(peer, Broker, :settle_attempt, remote(args, opts), @forward_ms)
  catch
    # The owner is down, starts or runs an older version. Its journal still
    # has the attempt, so the caller tries again.
    _, _ -> {:error, :owner_unavailable}
  end

  defp search(args, opts) do
    replies =
      :erpc.multicall(Node.list(), Broker, :settle_attempt, remote(args, opts), @forward_ms)

    answers = for {:ok, answer} <- replies, answer != {:error, :not_found}, do: answer

    cond do
      answers != [] -> hd(answers)
      Enum.all?(replies, &match?({:ok, _}, &1)) -> {:error, :not_found}
      true -> {:error, :owner_unavailable}
    end
  end

  defp remote([id, outcome, options], opts), do: [id, outcome, broker(opts) ++ options]

  defp broker(opts), do: [broker: opts[:meter_broker] || Broker]

  # The broker restarts with its journal, so its absence is an outage.
  defp local(fun) do
    fun.()
  catch
    :exit, _ -> {:error, :ledger_unavailable}
  end

  @outages ~w(unavailable keys_unavailable ledger_unavailable owner_unavailable tls_required
    draining lease_expired expired fenced invalid_ack)a

  defp error(reason) when reason in @outages,
    do: {:unavailable, {503, %{error: reason}}}

  defp error(:conflict), do: {:conflict, {409, %{error: :conflict}}}
  defp error(:not_found), do: {:not_found, {404, %{error: :not_found}}}

  defp error(reason) when reason in [:forbidden, :invalid_charge_handle],
    do: {:denied, {403, %{error: reason}}}

  defp error(reason) when is_atom(reason), do: {:error, {400, %{error: reason}}}
end
