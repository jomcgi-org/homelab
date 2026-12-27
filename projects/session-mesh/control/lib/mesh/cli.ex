defmodule Mesh.CLI do
  @moduledoc "The credential comes from the environment, never from the principal being explained."
  alias Mesh.{DevCoordination, Policy, RouteSync, Runtime, Session, SessionSup}

  defmodule Escript do
    @moduledoc false

    # A standalone invocation needs dependencies but must never open the
    # service listener or collide with a running mesh on the same machine.
    def main(args) do
      Application.put_env(:session_mesh, :start_supervisor, false, persistent: true)
      {:ok, _} = Application.ensure_all_started(:session_mesh)

      case Mesh.CLI.main(args) do
        {:ok, _} -> :ok
        {:error, _} -> System.halt(1)
      end
    end
  end

  def main(args) do
    with {:ok, report} <- invoke(args) do
      IO.puts(Jason.encode!(printable(report), pretty: true))
      {:ok, report}
    else
      {:error, reason} = error ->
        IO.puts(:stderr, "mesh failed (#{inspect(reason)})")
        error
    end
  end

  defp invoke(["dev", "ingress"] = args), do: run(args, [])
  defp invoke(["dev", "coordination"] = args), do: run(args, [])

  defp invoke(["explain" | _] = args) do
    if System.get_env("MESH_CONTROL_URL"), do: run(args, []), else: invoke_local(args)
  end

  defp invoke(args), do: invoke_local(args)

  defp invoke_local(args) do
    with {:ok, opts} <- Mesh.Application.options() do
      if Process.whereis(opts[:name] || Mesh.Supervisor) do
        run(args, opts)
      else
        opts = put_in(opts[:config].http.enabled, false)

        with {:ok, supervisor} <- Mesh.Supervisor.start_link(opts) do
          try do
            run(args, opts)
          after
            Supervisor.stop(supervisor)
          end
        end
      end
    end
  end

  def run(["dev", "ingress"], opts), do: Mesh.DevIngress.run(opts)
  def run(["dev", "coordination"], opts), do: DevCoordination.run(opts)

  def run(["explain", "--tenant", tenant, "--zone", source, target], opts),
    do: run(["explain", "--tenant", tenant, "zone:" <> source, "zone:" <> target], opts)

  def run(["explain", "--tenant", tenant, source, target], opts) do
    credential = opts[:credential] || System.get_env("MESH_CREDENTIAL")

    case Keyword.get(opts, :control_url, System.get_env("MESH_CONTROL_URL")) do
      url when is_binary(url) ->
        remote_explain(url, credential, %{tenant: tenant, source: source, target: target})

      _ ->
        local_explain(tenant, source, target, opts)
    end
  end

  def run(_, _), do: {:error, :invalid_arguments}

  defp remote_explain(_, credential, _) when credential in [nil, ""], do: {:error, :unauthorized}

  defp remote_explain(url, credential, args) do
    with {:ok, uri} <- URI.new(url),
         true <- is_binary(uri.host) and is_nil(uri.userinfo) and is_nil(uri.query) and
                   is_nil(uri.fragment) and
                   (uri.scheme == "https" or
                      (uri.scheme == "http" and uri.host in ["localhost", "127.0.0.1", "::1"])) do
      headers = [{"content-type", "application/json"}, {"x-mesh-authorization", "Bearer " <> credential}]
      endpoint = String.trim_trailing(url, "/") <> "/explain"
      request = Finch.build(:post, endpoint, headers, Jason.encode!(args))

      case Finch.start_link(name: __MODULE__.Control) do
        {:ok, pid} ->
          try do
            send_request(request)
          after
            Supervisor.stop(pid)
          end

        {:error, {:already_started, _}} ->
          send_request(request)
      end
    else
      _ -> {:error, :invalid_control_url}
    end
  rescue
    _ -> {:error, :unavailable}
  catch
    :exit, _ -> {:error, :unavailable}
  end

  defp send_request(request) do
    case Finch.request(request, __MODULE__.Control, receive_timeout: 5_000) do
      {:ok, %{status: 200, body: body}} ->
        case Jason.decode(body) do
          {:ok, %{"decisions" => _} = report} -> {:ok, report}
          _ -> {:error, :invalid_response}
        end

      {:ok, %{status: 401}} -> {:error, :unauthorized}
      {:ok, %{status: 403}} -> {:error, :forbidden}
      {:ok, %{status: 404}} -> {:error, :not_found}
      _ -> {:error, :unavailable}
    end
  end

  defp local_explain(tenant, source, target, opts) do
    credential = opts[:credential] || System.get_env("MESH_CREDENTIAL")

    with {:ok, admin} <- Runtime.verify_caller(credential, opts),
         # Gate lookups before revealing whether a route exists. Policy.explain
         # rechecks the current snapshot and records the audited decision.
         true <- Policy.tenant_admin?(admin, tenant, opts),
         {:ok, from} <- resolve(tenant, source, opts),
         {:ok, to} <- resolve(tenant, target, opts) do
      Policy.explain(admin, tenant, from, to, opts)
    else
      false -> {:error, :forbidden}
      error -> error
    end
  end

  defp resolve(_, "zone:" <> zone, _) when zone != "", do: {:ok, zone}
  defp resolve(_, "zone:", _), do: {:error, :invalid_arguments}

  defp resolve(tenant, "route:" <> id, opts) do
    case route_target(tenant, id, opts) do
      {:ok, _} = found ->
        found

      {:error, :not_found} ->
        {adapter, runtime_opts} = Runtime.adapter(opts)
        adapter.lookup_route(tenant, id, runtime_opts)

      {:error, :retired} ->
        {:error, :not_found}

      error ->
        error
    end
  end

  defp resolve(tenant, actor, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor, tenant, actor}, opts),
         {:ok, info} <- Session.info(pid) do
      {:ok, info.principal}
    else
      {:error, :not_found} ->
        with {:error, :retired} <- route_target(tenant, actor, opts), do: {:error, :not_found}
    end
  end

  # The session that claimed an alias can outlive its binding, and an alias that
  # an admin bound has no session. Only the route table names the current owner,
  # and its retirement is final: a session or the runtime can still remember it.
  defp route_target(tenant, id, opts) do
    routes = Keyword.take(opts, [:route_table])

    case RouteSync.lookup_route(id, [tenant_id: tenant] ++ routes) do
      {:ok, %{route_kind: :named} = route} ->
        {:ok, %{tenant_id: tenant, zone: route.owner_zone}}

      {:error, :revoked} ->
        {:error, :retired}

      _ ->
        # An alias whose lease expired has no owner to name either.
        if RouteSync.route_retired?(id, routes) or
             expired_alias?(id, routes),
           do: {:error, :retired},
           else: session_target(tenant, id, opts)
    end
  end

  defp expired_alias?(id, routes), do: match?({:ok, _}, RouteSync.named_route(id, routes))

  defp session_target(tenant, id, opts) do
    with {:ok, pid} <- SessionSup.lookup({:route, tenant, id}, opts),
         {:ok, info} <- Session.info(pid),
         do: {:ok, info.principal}
  end

  def printable(%{decisions: decisions} = report) do
    decisions =
      Map.new(decisions, fn
        {capability, {:deny, reason}} -> {capability, %{decision: :deny, reason: reason}}
        {capability, :allow} -> {capability, %{decision: :allow}}
      end)

    %{report | decisions: decisions}
  end

  def printable(report), do: report
end
