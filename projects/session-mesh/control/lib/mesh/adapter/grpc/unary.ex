defmodule Mesh.Adapter.GRPC.Unary do
  @moduledoc """
  gRPC client adapter for unary calls. One process owns the HTTP/2 connection:

      caller -- request --> connection -- one write: HEADERS and DATA --> server
      caller <-- complete response -- connection <-- HEADERS, DATA, trailers --

  The Mint adapter of the library uses one process more for each call and sends
  a message for each frame. On a host that sleeps between requests, each of
  these steps adds a wakeup. The caller encodes and decodes the messages.

  A `GRPC.RPCError` is an answer. Each other error means that no complete answer
  came: `:timeout` after the deadline and a margin, else the loss of the call.
  A closed connection keeps its process, as in the Mint adapter.

  Each call carries an absolute deadline, because it can wait while the
  connection blocks in a write. The connection sends nothing for a call that is
  past its deadline or whose caller has ended, and it resets an open one.
  """
  @behaviour GRPC.Client.Adapter
  use GenServer
  alias GRPC.RPCError
  alias Mint.{HTTP, HTTP2}
  require Logger

  # The server enforces the deadline first. Past this margin the call is lost.
  @grace_ms 500
  @settings [initial_window_size: 8_000_000, max_frame_size: 8_000_000]

  @impl GRPC.Client.Adapter
  def connect(%{host: host, port: port} = channel, opts) do
    # A failed start must not end the process that opens the channel.
    Process.flag(:trap_exit, true)
    ssl = if channel.cred, do: channel.cred.ssl, else: []
    transport_opts = Keyword.merge(opts[:transport_opts] || [], ssl)
    scheme = if channel.scheme == "https", do: :https, else: :http
    opts = [protocols: [:http2], client_settings: @settings, transport_opts: transport_opts]

    case GenServer.start_link(__MODULE__, {scheme, host, port, opts}) do
      {:ok, pid} -> {:ok, %{channel | adapter_payload: %{conn_pid: pid}}}
      {:error, reason} -> {:error, "Error while opening connection: #{inspect(reason)}"}
    end
  end

  @impl GRPC.Client.Adapter
  def disconnect(%{adapter_payload: %{conn_pid: pid}} = channel) do
    if pid, do: GenServer.call(pid, :disconnect)
    {:ok, %{channel | adapter_payload: %{conn_pid: nil}}}
  end

  @impl GRPC.Client.Adapter
  def send_request(%{channel: %{adapter_payload: %{conn_pid: pid}}} = stream, message, opts) do
    {timeout, opts} = Keyword.pop!(opts, :timeout)
    deadline = now() + timeout

    response =
      with {:ok, data, _} <- GRPC.Message.to_data(message, opts) do
        # The connection adds the timeout, from the time that is left then.
        headers = GRPC.Transport.HTTP2.client_headers_without_reserved(stream, opts)
        # The connection answers one margin after the deadline. The second
        # margin is for a connection that blocks in a write.
        call(pid, {:call, stream.path, headers, data, deadline}, timeout + 2 * @grace_ms)
      end

    GRPC.Client.Stream.put_payload(stream, :response, response)
  end

  defp call(pid, request, limit) do
    GenServer.call(pid, request, limit)
  catch
    :exit, {:timeout, _} -> {:error, :timeout}
    :exit, _ -> {:error, :closed}
  end

  @impl GRPC.Client.Adapter
  def receive_data(%{payload: %{response: response}} = stream, _opts) do
    with {:ok, response} <- response,
         :ok <- status(response.status, List.keyfind(response.headers, "grpc-status", 0)) do
      data = response.data |> Enum.reverse() |> IO.iodata_to_binary()

      case GRPC.Message.from_data(%{compressor: nil}, data) do
        {:ok, message, ""} -> {:ok, stream.codec.decode(message, stream.response_mod)}
        _ -> malformed()
      end
    end
  rescue
    _ -> malformed()
  end

  defp status(200, {_, "0"}), do: :ok

  defp status(_, {_, value}) when value != "0" do
    case Integer.parse(value) do
      {code, ""} -> {:error, RPCError.exception(code, "the server refused the call")}
      _ -> malformed()
    end
  end

  # An answer without a gRPC status comes from a proxy or a broken server.
  defp status(code, _), do: {:error, {:http_status, code}}

  defp malformed, do: {:error, RPCError.exception(:internal, "malformed response")}

  @impl GRPC.Client.Adapter
  def send_headers(_, _), do: raise(ArgumentError, "unary calls only")
  @impl GRPC.Client.Adapter
  def send_data(_, _, _), do: raise(ArgumentError, "unary calls only")
  @impl GRPC.Client.Adapter
  def end_stream(_), do: raise(ArgumentError, "unary calls only")
  @impl GRPC.Client.Adapter
  def cancel(_), do: raise(ArgumentError, "unary calls only")

  @impl GenServer
  def init({scheme, host, port, opts}) do
    case HTTP.connect(scheme, host, port, opts) do
      {:ok, conn} ->
        {:ok, %{conn: conn, calls: %{}, unsent: []}}

      {:error, reason} ->
        Logger.warning("no gRPC connection to #{inspect(host)}:#{port}: #{inspect(reason)}")
        {:stop, {:shutdown, reason}}
    end
  end

  @impl GenServer
  def handle_call(:disconnect, _, state) do
    {:ok, conn} = HTTP2.close(state.conn)
    {:stop, :normal, :ok, %{state | conn: conn}}
  end

  def handle_call({:call, path, headers, data, deadline}, {caller, _} = from, state) do
    if wanted?(caller, deadline) do
      # The encoder of the library cuts this to whole seconds. The protocol
      # permits eight digits of milliseconds.
      left = (deadline - now()) |> max(1) |> min(99_999_999)
      headers = [{"grpc-timeout", "#{left}m"} | headers]
      whole? = state.unsent == [] and byte_size(data) <= window(state.conn)

      case HTTP2.request(state.conn, "POST", path, headers, if(whole?, do: data, else: :stream)) do
        {:ok, conn, ref} ->
          call = %{
            from: from,
            deadline: deadline,
            timer: Process.send_after(self(), {:overdue, ref}, deadline + @grace_ms, abs: true),
            monitor: Process.monitor(caller, tag: {:caller_down, ref}),
            status: nil,
            headers: [],
            data: []
          }

          state = %{state | conn: conn, calls: Map.put(state.calls, ref, call)}
          {:noreply, if(whole?, do: state, else: send_rest(state, state.unsent ++ [{ref, data}]))}

        {:error, conn, reason} ->
          {:reply, {:error, reason}, %{state | conn: conn}}
      end
    else
      {:reply, {:error, :timeout}, state}
    end
  end

  @impl GenServer
  def handle_info({:overdue, ref}, state), do: {:noreply, state |> reset(ref) |> settle()}

  def handle_info({{:caller_down, ref}, _, _, _, _}, state),
    do: {:noreply, state |> reset(ref) |> settle()}

  def handle_info(message, state) do
    case HTTP2.stream(state.conn, message) do
      :unknown -> {:noreply, state}
      {:ok, conn, events} -> {:noreply, handle_events(state, conn, events)}
      {:error, conn, _, events} -> {:noreply, handle_events(state, conn, events)}
    end
  end

  defp handle_events(state, conn, events),
    do: events |> Enum.reduce(%{state | conn: conn}, &event/2) |> settle()

  # After GOAWAY the connection still reads the answers to open calls.
  defp settle(state) do
    if HTTP2.open?(state.conn, :read),
      do: send_rest(state, state.unsent),
      else: Enum.reduce(Map.keys(state.calls), state, &answer(&2, &1, {:error, :closed}))
  end

  defp event({:done, ref}, state) when is_map_key(state.calls, ref),
    do: answer(state, ref, {:ok, state.calls[ref]})

  defp event({:error, ref, reason}, state), do: answer(state, ref, {:error, reason})

  defp event({kind, ref, value}, state) when is_map_key(state.calls, ref) do
    update_in(state.calls[ref], fn call ->
      case kind do
        :status -> %{call | status: value}
        # Trailers go first, because the last status counts.
        :headers -> %{call | headers: value ++ call.headers}
        :data -> %{call | data: [value | call.data]}
        _ -> call
      end
    end)
  end

  defp event(_, state), do: state

  # End a call that has no answer yet, and tell the server to stop its work.
  defp reset(state, ref) do
    state = answer(state, ref, {:error, :timeout})

    case HTTP2.cancel_request(state.conn, ref) do
      {:ok, conn} -> %{state | conn: conn}
      {:error, conn, _} -> %{state | conn: conn}
    end
  end

  defp wanted?(caller, deadline), do: now() < deadline and Process.alive?(caller)
  defp now, do: System.monotonic_time(:millisecond)

  defp answer(state, ref, result) do
    case Map.pop(state.calls, ref) do
      {nil, _} ->
        state

      {call, calls} ->
        Process.cancel_timer(call.timer)
        Process.demonitor(call.monitor, [:flush])
        GenServer.reply(call.from, result)
        %{state | calls: calls, unsent: List.keydelete(state.unsent, ref, 0)}
    end
  end

  defp window(conn),
    do: min(conn |> HTTP2.get_window_size(:connection), HTTP2.get_server_setting(conn, :initial_window_size))

  # Requests that did not fit in the send window of the server, oldest first.
  defp send_rest(state, unsent) do
    Enum.reduce(unsent, %{state | unsent: []}, fn {ref, data}, state ->
      %{from: {caller, _}, deadline: deadline} = state.calls[ref]

      if wanted?(caller, deadline),
        do: send_part(state, ref, data),
        else: reset(state, ref)
    end)
  end

  defp send_part(state, ref, data) do
    size =
      HTTP2.get_window_size(state.conn, :connection)
      |> min(HTTP2.get_window_size(state.conn, {:request, ref}))
      |> min(byte_size(data))
      |> max(0)

    <<part::binary-size(size), rest::binary>> = data

    with {:ok, conn} <- write(state.conn, ref, part),
         {:ok, conn} <- if(rest == "", do: write(conn, ref, :eof), else: {:ok, conn}) do
      unsent = if rest == "", do: state.unsent, else: state.unsent ++ [{ref, rest}]
      %{state | conn: conn, unsent: unsent}
    else
      {:error, conn, reason} -> answer(%{state | conn: conn}, ref, {:error, reason})
    end
  end

  defp write(conn, _, ""), do: {:ok, conn}
  defp write(conn, ref, data), do: HTTP2.stream_request_body(conn, ref, data)
end
