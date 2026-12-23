defmodule Mesh.CLI do
  @moduledoc "The credential comes from the environment, never from the principal being explained."
  alias Mesh.{DevCoordination, Policy, Runtime, Session, SessionSup}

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

  defp invoke(args) do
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

  def run(["explain", "--tenant", tenant, source, target], opts) do
    credential = opts[:credential] || System.get_env("MESH_CREDENTIAL")

    with {:ok, admin} <- Runtime.verify_caller(credential, opts),
         true <- tenant_admin?(admin, tenant, opts),
         {:ok, from} <- resolve(tenant, source, opts),
         {:ok, to} <- resolve(tenant, target, opts) do
      Policy.explain(admin, tenant, from, to, opts)
    else
      false -> {:error, :forbidden}
      error -> error
    end
  end

  def run(_, _), do: {:error, :invalid_arguments}

  # Gate lookups before revealing whether a route exists. Policy.explain
  # rechecks the current snapshot and records the audited decision.
  defp tenant_admin?(admin, tenant, opts) do
    with true <- admin.tenant_id == tenant,
         {:ok, snapshot} <- Mesh.PolicyStore.get_snapshot(opts[:table] || :mesh_policy_store),
         {:ok, policy} <- Map.fetch(snapshot.tenants, tenant) do
      admin.zone in policy.admin_zones or Enum.any?(admin.groups, &(&1 in policy.admin_groups))
    else
      _ -> false
    end
  end

  defp resolve(tenant, "route:" <> id, opts) do
    case SessionSup.lookup({:route, tenant, id}, opts) do
      {:ok, pid} ->
        route_owner(pid)

      {:error, :not_found} ->
        {adapter, runtime_opts} = Runtime.adapter(opts)
        adapter.lookup_route(tenant, id, runtime_opts)
    end
  end

  defp resolve(tenant, actor, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor, tenant, actor}, opts),
         {:ok, info} <- Session.info(pid) do
      {:ok, info.principal}
    else
      {:error, :not_found} ->
        case SessionSup.lookup({:route, tenant, actor}, opts) do
          {:ok, pid} -> route_owner(pid)
          {:error, :not_found} -> {:ok, actor}
        end
    end
  end

  defp route_owner(pid) do
    with {:ok, info} <- Session.info(pid), do: {:ok, info.principal}
  end

  defp printable(%{decisions: decisions} = report) do
    decisions =
      Map.new(decisions, fn
        {capability, {:deny, reason}} -> {capability, %{decision: :deny, reason: reason}}
        {capability, :allow} -> {capability, %{decision: :allow}}
      end)

    %{report | decisions: decisions}
  end

  defp printable(report), do: report
end
