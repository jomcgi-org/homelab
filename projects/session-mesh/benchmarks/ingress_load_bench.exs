# Run with the control project's Mint dependency or as a standalone Elixir script.
unless Code.ensure_loaded?(Mint.HTTP), do: Mix.install([{:mint, "~> 1.9"}])
{:ok, _} = Application.ensure_all_started(:mint)
{:ok, _} = Application.ensure_all_started(:inets)

defmodule IngressLoad do
  alias Mint.HTTP

  def run do
    mode = System.get_env("MESH_INGRESS_MODE", "ext_authz")
    routes = number("ROUTES", 100)
    streams = number("STREAMS", 2000)
    seconds = number("DURATION_S", 60)
    true = mode in ["ext_authz", "rds"] and routes in [100, 1000, 3000]
    verify_envoy!(mode, routes)
    hosts = hosts(routes)
    url = URI.new!(System.get_env("ENVOY_URL", "http://127.0.0.1:8080"))
    scheme = Map.fetch!(%{"http" => :http, "https" => :https}, url.scheme)
    token = System.fetch_env!("MESH_CREDENTIAL")

    connect = fn mode ->
      HTTP.connect(scheme, url.host, url.port,
        mode: mode,
        protocols: [:http1],
        transport_opts: [timeout: 5000]
      )
    end

    # Spread admissions below the default per-address rate limit.
    parent = self()

    tasks =
      for i <- 0..(streams - 1) do
        if rem(i, 50) == 0, do: Process.sleep(100)
        headers = headers(hosts, i, token)

        Task.async(fn ->
          with {:ok, conn} <- connect.(:active),
               {:ok, conn, _} <-
                 HTTP.request(
                   conn,
                   "GET",
                   "/events",
                   [{"accept", "text/event-stream"} | headers],
                   nil
                 ) do
            stream(conn, parent, :opening)
          else
            _ -> failed(parent, :opening, :connect)
          end
        end)
      end

    opened =
      Enum.count(tasks, fn _ ->
        receive do
          :ready -> true
          :failed -> false
        after
          20_000 -> raise "stream startup stalled"
        end
      end)

    started = now()

    {samples, errors} =
      if opened > 0 do
        {:ok, conn} = connect.(:passive)
        # Discard the first request on the probe connection.
        {:ok, conn} = probe(conn, headers(hosts, 0, token))
        warm(conn, hosts, token, now() + seconds * 1000, 0, [], 0)
      else
        {[], 0}
      end

    elapsed = now() - started
    Enum.each(tasks, &send(&1.pid, :finish))
    results = Task.await_many(tasks, 15_000)
    resets = opened - Enum.count(results, &(&1 == :ok))

    report = %{
      mode: mode,
      envoy: "1.40.2",
      routes: routes,
      streams: streams,
      opened: opened,
      requested_duration_s: seconds,
      elapsed_ms: elapsed,
      stream_resets: resets,
      stream_results: Enum.frequencies(results),
      warm_errors: errors,
      warm_samples: length(samples),
      warm_ms: percentiles(samples)
    }

    IO.puts(:json.encode(report))
    if opened != streams or resets > 0 or errors > 0, do: System.halt(1)
  end

  defp number(name, default) do
    n = System.get_env(name, to_string(default)) |> String.to_integer()
    if n < 1, do: raise("#{name} must be positive")
    n
  end

  defp admin(path) do
    url = System.get_env("ENVOY_ADMIN", "http://127.0.0.1:9901") <> path

    {:ok, {{_, 200, _}, _, body}} =
      :httpc.request(:get, {String.to_charlist(url), []}, [timeout: 10_000], body_format: :binary)

    :json.decode(body)
  end

  defp verify_envoy!(mode, routes) do
    unless admin("/server_info")["version"] =~ "/1.40.2/", do: raise("expected Envoy 1.40.2")
    key = if mode == "rds", do: "dynamic_route_configs", else: "static_route_configs"

    hosts =
      for config <- admin("/config_dump")["configs"],
          %{"route_config" => %{"name" => "mesh_routes", "virtual_hosts" => hosts}} <-
            config[key] || [],
          host <- hosts,
          do: host["name"]

    valid =
      if mode == "rds", do: length(hosts -- ["unmapped"]) == routes, else: hosts == ["sandbox"]

    unless valid,
      do: raise("Envoy route configuration does not match MESH_INGRESS_MODE and ROUTES")
  end

  defp hosts(routes) do
    names =
      if path = System.get_env("HOSTS_FILE") do
        File.read!(path) |> String.split()
      else
        for i <- 1..routes do
          id = Integer.to_string(i, 16) |> String.downcase() |> String.pad_leading(32, "0")
          "dev-#{id}.apps.localhost"
        end
      end

    true = length(names) == routes and length(Enum.uniq(names)) == routes
    List.to_tuple(names)
  end

  defp headers(hosts, i, token) do
    [
      {"host", elem(hosts, rem(i, tuple_size(hosts)))},
      {"x-mesh-authorization", "Bearer " <> token}
    ]
  end

  # A 200 alone is insufficient. Count a stream only when its SSE body starts.
  defp stream(conn, parent, state) do
    receive do
      :finish ->
        HTTP.close(conn)
        :ok

      message ->
        case HTTP.stream(conn, message) do
          {:ok, next, events} -> events(events, next, parent, state)
          _ -> failed(parent, state, :closed)
        end
    after
      10_000 -> failed(parent, state, :stalled)
    end
  end

  defp events([], conn, parent, state), do: stream(conn, parent, state)

  defp events([event | rest], conn, parent, state) do
    case event do
      {:status, _, status} when status != 200 ->
        failed(parent, state, "HTTP #{status}")

      {:headers, _, headers} when state == :opening ->
        if Enum.any?(headers, fn {k, v} ->
             k == "content-type" and String.starts_with?(v, "text/event-stream")
           end) do
          events(rest, conn, parent, :headers)
        else
          failed(parent, state, :invalid_sse)
        end

      {:data, _, data} when state == :headers and byte_size(data) > 0 ->
        send(parent, :ready)
        events(rest, conn, parent, :live)

      {:done, _} ->
        failed(parent, state, :ended)

      {:error, _, _} ->
        failed(parent, state, :reset)

      _ ->
        events(rest, conn, parent, state)
    end
  end

  defp failed(parent, state, reason) do
    if state != :live, do: send(parent, :failed)
    reason
  end

  defp now, do: System.monotonic_time(:millisecond)

  defp warm(conn, hosts, token, deadline, i, times, errors) do
    if now() >= deadline and i >= tuple_size(hosts) do
      HTTP.close(conn)
      {times, errors}
    else
      headers = headers(hosts, i, token)
      {us, {status, conn}} = :timer.tc(fn -> probe(conn, headers) end)
      Process.sleep(10)

      case status do
        :ok -> warm(conn, hosts, token, deadline, i + 1, [us | times], errors)
        :error -> warm(conn, hosts, token, deadline, i + 1, times, errors + 1)
      end
    end
  end

  defp probe(conn, headers) do
    {:ok, conn, _} = HTTP.request(conn, "GET", "/", headers, nil)
    response(conn, :error)
  end

  defp response(conn, status) do
    {:ok, conn, events} = HTTP.recv(conn, 0, 10_000)
    status = if Enum.any?(events, &match?({:status, _, 200}, &1)), do: :ok, else: status

    if Enum.any?(events, &match?({:done, _}, &1)),
      do: {status, conn},
      else: response(conn, status)
  end

  defp percentiles([]), do: nil

  defp percentiles(times) do
    sorted = Enum.sort(times)

    for p <- [50, 95, 99], into: %{} do
      {"p#{p}", Enum.at(sorted, ceil(p * length(sorted) / 100) - 1) / 1000}
    end
  end
end

IngressLoad.run()
