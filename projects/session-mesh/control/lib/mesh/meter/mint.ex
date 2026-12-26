defmodule Mesh.Meter.Mint do
  @moduledoc """
  Issues charge tokens to a service that calls the LLM provider itself, such as
  an external broker. extensions.meter.charge_token_mint_zones lists the caller
  zones and is empty by default. The token always carries the tenant of the
  verified caller. The caller states every other attribution field, so list
  only zones that belong to trusted services, never a zone of a workload.

  extensions.meter.charge_handle_admit_zones lists the zones that never get a
  token. Such a caller can only admit a call for the charge handle of an open
  ingress stream, and Mesh.Meter.Service takes the attribution from that stream.
  """
  alias Mesh.{Audit, Principal}
  alias Mesh.Meter.ChargeToken

  @claims ~w(subjects limits actor_uid activation_id session_id request_id trace_id)
  @fields ["ttl_seconds" | @claims]
  @default_ttl 60
  # The meter ends a lease with its token. A streamed provider call needs a
  # token that outlives the stream.
  @ttl_range 5..3_600

  @spec authorize(Principal.t(), keyword()) :: :ok | {:error, :forbidden}
  def authorize(principal, opts) do
    if principal.zone in opts[:config].extensions.meter.charge_token_mint_zones,
      do: :ok,
      else: {:error, :forbidden}
  end

  @doc "Allows the zones that may admit and settle calls."
  @spec authorize_metering(Principal.t(), keyword()) :: :ok | {:error, :forbidden}
  def authorize_metering(principal, opts) do
    if principal.zone in opts[:config].extensions.meter.charge_handle_admit_zones,
      do: :ok,
      else: authorize(principal, opts)
  end

  @spec mint(Principal.t(), term(), keyword()) :: {:ok, map()} | {:error, atom()}
  def mint(principal, request, opts) do
    with :ok <- authorize(principal, opts), do: issue(principal, request, opts)
  end

  @doc false
  # Only for a request whose attribution the control plane made itself.
  def issue(principal, request, opts) do
    with {:ok, ttl} <- validate(principal, request) do
      jti = Base.url_encode64(:crypto.strong_rand_bytes(16), padding: false)
      exp = System.system_time(:second) + ttl

      claims =
        request
        |> Map.take(@claims)
        |> Map.merge(%{
          "jti" => jti,
          "exp" => exp,
          "tenant_id" => principal.tenant_id,
          "workload_asserted" => false
        })

      with {:ok, token} <- ChargeToken.mint(claims, Keyword.take(opts, [:keys_server])) do
        audit(principal, request, opts)
        {:ok, %{charge_token: token, jti: jti, expires_at: exp}}
      end
    end
  end

  defp validate(principal, request) when is_map(request) do
    ttl = Map.get(request, "ttl_seconds", @default_ttl)

    cond do
      Map.keys(request) -- @fields != [] -> {:error, :unknown_field}
      not (is_integer(ttl) and ttl in @ttl_range) -> {:error, :invalid_ttl}
      not own_tenant?(request["subjects"], principal.tenant_id) -> {:error, :invalid_subject}
      true -> {:ok, ttl}
    end
  end

  defp validate(_, _), do: {:error, :invalid_request}

  defp own_tenant?(subjects, tenant) when is_list(subjects) do
    Enum.all?(subjects, fn
      %{"kind" => "tenant", "id" => id} -> id == tenant
      _ -> true
    end)
  end

  defp own_tenant?(_, _), do: false

  defp audit(principal, request, opts) do
    ids = Map.take(request, ~w(actor_uid activation_id session_id request_id trace_id))

    Audit.record(
      :charge_token,
      Map.merge(ids, %{"tenant_id" => principal.tenant_id, "actor_id" => principal.actor_id}),
      server: opts[:audit_server] || Audit,
      metrics_table: opts[:metrics_table]
    )
  end
end
