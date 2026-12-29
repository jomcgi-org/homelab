defmodule Mesh.EnvoyModuleFake do
  @moduledoc """
  The module side of the control protocol. It sends each command to the test and
  answers a lookup from `open`, a map of handle => fields. With `sizes: true`, the
  test also gets `{:size, pid, type, bytes}` for each line.
  """
  import ExUnit.Assertions

  def dir do
    # A socket path has at most 107 bytes, so do not use a long temporary path.
    dir = "/tmp/mesh-#{System.pid()}-#{System.unique_integer([:positive])}"
    File.mkdir_p!(dir)
    ExUnit.Callbacks.on_exit(fn -> File.rm_rf!(dir) end)
    dir
  end

  def connect(path, opts \\ []) do
    test = self()

    pid =
      spawn_link(fn ->
        socket = socket(path)
        if Keyword.get(opts, :hello, true), do: write(socket, %{type: "hello", v: 1})
        loop(socket, test, Map.new(opts))
      end)

    %{pid: pid}
  end

  # As the module does: a new control plane can still prepare its socket.
  defp socket(path, tries \\ 100) do
    case :gen_tcp.connect({:local, path}, 0, [:binary, packet: :line, buffer: 131_072, active: true]) do
      {:ok, socket} ->
        socket

      {:error, _} when tries > 0 ->
        Process.sleep(20)
        socket(path, tries - 1)
    end
  end

  def raw(fake, line), do: send(fake.pid, {:raw, line})
  def open(fake, handle, fields), do: send(fake.pid, {:open, handle, fields})
  def answer(fake, on), do: send(fake.pid, {:answer, on})

  @doc "The module sends this at once, or as its answer to the next question."
  def stats(fake, active, cuts, at \\ :now) do
    line = Jason.encode!(%{type: "stats", active_streams: active, cuts: cuts}) <> "\n"
    send(fake.pid, if(at == :now, do: {:raw, line}, else: {:stats, line}))
  end

  defp loop(socket, test, opts) do
    receive do
      {:raw, line} ->
        :ok = :gen_tcp.send(socket, line)
        loop(socket, test, opts)

      {:open, handle, fields} ->
        loop(socket, test, Map.update(opts, :open, %{handle => fields}, &Map.put(&1, handle, fields)))

      {:answer, on} ->
        loop(socket, test, Map.put(opts, :answer, on))

      {:stats, line} ->
        loop(socket, test, Map.put(opts, :stats, line))

      {:tcp, socket, part} ->
        line = Map.get(opts, :part, "") <> part

        # A line above the buffer comes in parts.
        if String.ends_with?(part, "\n"),
          do: command(line, socket, test, Map.delete(opts, :part)),
          else: loop(socket, test, Map.put(opts, :part, line))

      {:tcp_closed, _} ->
        send(test, {:control, self(), :closed})
    end
  end

  defp command(line, socket, test, opts) do
    message = Jason.decode!(line)
    send(test, {:control, self(), message})
    if opts[:sizes], do: send(test, {:size, self(), message["type"], byte_size(line)})

    if message["type"] == "lookup_handle" and Map.get(opts, :answer, true) do
      fields = get_in(opts, [Access.key(:open, %{}), message["handle"]])
      result = %{type: "handle_result", req_id: message["req_id"], open: fields != nil}
      write(socket, Map.merge(fields || %{}, result))
    end

    {line, opts} = if message["type"] == "stats", do: Map.pop(opts, :stats), else: {nil, opts}
    if line, do: :ok = :gen_tcp.send(socket, line)
    loop(socket, test, opts)
  end

  # The control plane can close a replaced connection first. The loop then ends.
  defp write(socket, message), do: :gen_tcp.send(socket, [Jason.encode!(message), "\n"])

  def next(%{pid: pid}) do
    assert_receive {:control, ^pid, message}, 3_000
    message
  end

  @doc "The key and the lease that follow a hello."
  def leased(fake) do
    assert %{"type" => "grant_key", "kid" => kid, "key_b64" => key} = next(fake)
    assert %{"type" => "lease", "epoch" => epoch, "ttl_ms" => ttl} = next(fake)
    assert %{"type" => "lookup_handle"} = next(fake)
    %{kid: kid, key: Base.decode64!(key), epoch: epoch, ttl: ttl}
  end

  @doc "Checks the signature as the module does, and returns the payload."
  def verify!(grant, %{key: key} = lease) do
    [signed, mac] = String.split(grant, ".")
    assert Base.url_decode64!(mac, padding: false) == :crypto.mac(:hmac, :sha256, key, signed)
    payload = signed |> Base.url_decode64!(padding: false) |> Jason.decode!()
    assert payload["kid"] == lease.kid and payload["epoch"] == lease.epoch
    payload
  end
end
