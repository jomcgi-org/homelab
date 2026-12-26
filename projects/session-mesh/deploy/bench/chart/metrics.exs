# Run in the benchmark release only. The observer has no write endpoints.
defmodule Bench.Observer do
  import Plug.Conn

  def init(opts), do: opts

  def call(%{request_path: "/metrics"} = conn, _) do
    extra = """
    process_resident_memory_bytes #{field("/proc/self/status", "VmRSS") * 1024}
    beam_process_count #{:erlang.system_info(:process_count)}
    session_mesh_routes_live #{length(Mesh.RouteSync.list_routes())}
    """

    send_resp(conn, 200, extra <> Mesh.Metrics.render(live: []))
  end

  def call(%{request_path: "/identity"} = conn, info) do
    send_resp(conn, 200, Jason.encode!(Map.put(info, :peers, length(Node.list()))))
  end

  def call(conn, _), do: send_resp(conn, 404, "")

  defp field(path, name) do
    [_, number] = Regex.run(~r/^#{name}:\s+(\d+)/m, File.read!(path))
    String.to_integer(number)
  end

  def start do
    [_, cpu] = Regex.run(~r/^model name\s*:\s*(.+)$/m, File.read!("/proc/cpuinfo"))

    info = %{
      boot: Base.encode16(:crypto.strong_rand_bytes(16)),
      image: System.fetch_env!("IMAGE"),
      node: System.fetch_env!("NODE"),
      cpu: cpu,
      architecture: to_string(:erlang.system_info(:system_architecture)),
      mtu: case File.read("/sys/class/net/eth0/mtu") do
        {:ok, value} -> String.to_integer(String.trim(value))
        _ -> nil
      end,
      cpus: :erlang.system_info(:logical_processors),
      memoryKB: field("/proc/meminfo", "MemTotal")
    }

    child = Supervisor.child_spec({Bandit, plug: {__MODULE__, info}, ip: {0, 0, 0, 0}, port: 4002},
      id: __MODULE__
    )
    {:ok, _} = Supervisor.start_child(Mesh.Supervisor, child)
  end
end

Bench.Observer.start()
