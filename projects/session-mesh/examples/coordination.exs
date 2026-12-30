# Compose publishes the control port on loopback. The listener of coordination.yaml
# is on 127.0.0.1 of the container, where Docker cannot forward a connection.
{:ok, opts} = Mesh.Application.options()
opts = put_in(opts[:config].http.ip, {0, 0, 0, 0})

Application.put_env(:session_mesh, :start_supervisor, false, persistent: true)
{:ok, _} = Application.ensure_all_started(:session_mesh)
{:ok, _} = Mesh.Supervisor.start_link(opts)

Process.sleep(:infinity)
