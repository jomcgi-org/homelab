defmodule Mesh.Meter.ChargeToken do
  @moduledoc """
  Dedicated Ed25519 credentials for the LLM broker. Pass a shared ETS set as
  :invalidated_jtis to end a sandbox request across brokers on the same node.
  A supplied set must outlive the tokens that it revokes.
  """
  alias Mesh.Keys

  @type_header "mesh-charge+jwt"
  @audience "llm-broker"
  @ids ~w(jti tenant_id session_id actor_uid activation_id request_id trace_id)a
  @optional_ids ~w(attempt_id usage_event_id holder_id)a
  @units ~w(customer_credits execution_budget provider_cash_exposure)

  @spec mint(map(), keyword()) :: {:ok, String.t()} | {:error, atom()}
  def mint(input, opts \\ []) do
    with {:ok, claims} <- validate(input, opts) do
      {kid, key} = Keys.current_key(:charge_token, keys(opts))
      header = %{"alg" => "EdDSA", "typ" => @type_header, "kid" => kid}
      {_, token} = JOSE.JWT.sign(key, header, claims) |> JOSE.JWS.compact()
      {:ok, token}
    end
  catch
    :exit, _ -> {:error, :keys_unavailable}
  end

  @spec verify(String.t(), keyword()) :: {:ok, map()} | {:error, atom()}
  def verify(token, opts \\ []) do
    with %{fields: %{"typ" => @type_header, "kid" => kid}} when is_binary(kid) <-
           JOSE.JWT.peek_protected(token),
         {:ok, key} <- Keys.get_key(:charge_token, kid, keys(opts)),
         {true, %{fields: %{"aud" => @audience} = fields}, _} <-
           JOSE.JWT.verify_strict(key, ["EdDSA"], token) do
      validate(fields, opts)
    else
      _ -> {:error, :invalid_token}
    end
  rescue
    # JOSE can raise or throw when a compact JWS is malformed.
    _ -> {:error, :invalid_token}
  catch
    :throw, _ -> {:error, :invalid_token}
    :exit, _ -> {:error, :keys_unavailable}
  end

  @spec invalidate(String.t(), keyword()) :: :ok
  def invalidate(jti, opts \\ []) do
    if table = opts[:invalidated_jtis] do
      :ets.insert(table, {jti, true})
    else
      :persistent_term.put({__MODULE__, keys(opts), jti}, true)
    end

    :ok
  end

  defp revoked?(jti, opts) do
    if table = opts[:invalidated_jtis] do
      :ets.member(table, jti)
    else
      :persistent_term.get({__MODULE__, keys(opts), jti}, false)
    end
  end

  defp keys(opts), do: opts[:keys_server] || opts[:keys] || Keys

  @doc false
  def validate(input, opts) when is_map(input) do
    ids = Map.new(@ids, &{&1, field(input, &1)})
    exp = field(input, :exp)
    asserted = field(input, :workload_asserted, false)
    subjects = field(input, :subjects)
    limits = field(input, :limits)

    cond do
      not Enum.all?(Map.values(ids), &opaque_id?/1) or
          not Enum.all?(@optional_ids, &optional_id?(input, &1)) or
          not is_integer(exp) or not is_boolean(asserted) ->
        {:error, :invalid_claims}

      exp <= System.system_time(:second) ->
        {:error, :expired}

      not (is_list(subjects) and subjects != [] and Enum.all?(subjects, &subject?/1)) ->
        {:error, :invalid_subject}

      not (is_list(limits) and limits != [] and Enum.all?(limits, &limit?/1)) or
          length(Enum.uniq_by(limits, &field(&1, :unit_kind))) != length(limits) ->
        {:error, :invalid_limits}

      revoked?(ids.jti, opts) ->
        {:error, :invalidated}

      true ->
        {:ok,
         Map.merge(ids, %{
           aud: @audience,
           exp: exp,
           workload_asserted: asserted,
           subjects: Enum.map(subjects, &%{kind: field(&1, :kind), id: field(&1, :id)}),
           limits:
             Enum.map(
               limits,
               &%{unit_kind: field(&1, :unit_kind), max_units: field(&1, :max_units)}
             )
         })}
    end
  end

  def validate(_, _), do: {:error, :invalid_claims}

  defp field(map, name, default \\ nil),
    do: Map.get(map, name, Map.get(map, Atom.to_string(name), default))

  @doc false
  def opaque_id?(s) do
    is_binary(s) and Regex.match?(~r/\A[A-Za-z0-9_.-]{1,128}\z/, s) and
      not Regex.match?(~r/\A\d{1,3}(?:\.\d{1,3}){3}\z/, s)
  end

  defp optional_id?(input, key) do
    case field(input, key, :absent) do
      :absent -> true
      id -> opaque_id?(id)
    end
  end

  defp subject?(subject) when is_map(subject) do
    kind = field(subject, :kind)
    id = field(subject, :id)

    is_binary(kind) and opaque_id?(id) and Regex.match?(~r/\A[a-zA-Z0-9_-]{1,256}\z/, kind)
  end

  defp subject?(_), do: false

  defp limit?(limit) when is_map(limit) do
    units = field(limit, :max_units)
    field(limit, :unit_kind) in @units and is_integer(units) and units in 1..0xFFFFFFFFFFFFFFFF
  end

  defp limit?(_), do: false
end
