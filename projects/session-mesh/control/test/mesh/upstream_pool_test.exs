defmodule Mesh.UpstreamPoolTest do
  use ExUnit.Case, async: true
  alias Mesh.UpstreamPool
  alias Mint.HTTP

  @key :key

  setup tags do
    opts = [name: Module.concat(__MODULE__, "Pool#{System.unique_integer([:positive])}")]
    opts = opts ++ [upstream_handoff_ms: tags[:handoff_ms] || 5_000]
    pool = start_supervised!({UpstreamPool, opts})
    {:ok, listener} = :gen_tcp.listen(0, [:binary, active: false, ip: {127, 0, 0, 1}])
    {:ok, port} = :inet.port(listener)
    %{pool: pool, listener: listener, port: port}
  end

  # The process that connects owns the client side. The test owns the server side.
  defp connect(ctx) do
    {:ok, http} = HTTP.connect(:http, "127.0.0.1", ctx.port, protocols: [:http1])
    http
  end

  defp accept(ctx) do
    {:ok, server} = :gen_tcp.accept(ctx.listener, 1_000)
    server
  end

  defp idle(ctx) do
    http = connect(ctx)
    server = accept(ctx)
    :ok = UpstreamPool.checkin(ctx.pool, @key, http)
    assert %{keys: keys, pending: pending} = :sys.get_state(ctx.pool)
    assert {map_size(keys), map_size(pending)} == {1, 0}
    {HTTP.get_socket(http), server}
  end

  # Runs a step in another process, which then waits to be killed.
  defp caller(fun) do
    test = self()

    pid =
      spawn(fn ->
        send(test, {:step, fun.()})
        Process.sleep(:infinity)
      end)

    assert_receive {:step, result}, 1_000
    {pid, result}
  end

  defp owner(socket) do
    with {:connected, pid} <- Port.info(socket, :connected), do: pid
  end

  defp assert_closed(ctx, server) do
    assert {:error, :closed} = :gen_tcp.recv(server, 0, 1_000)
    assert %{idle: idle, keys: keys, pending: pending} = :sys.get_state(ctx.pool)
    assert {idle, keys, pending} == {%{}, %{}, %{}}
  end

  test "a connection moves to the pool and back to one caller", ctx do
    {socket, server} = idle(ctx)
    assert owner(socket) == ctx.pool
    assert UpstreamPool.checkout(ctx.pool, :other) == nil

    http = UpstreamPool.checkout(ctx.pool, @key)
    assert HTTP.get_socket(http) == socket
    assert owner(socket) == self()
    assert UpstreamPool.checkout(ctx.pool, @key) == nil
    assert :sys.get_state(ctx.pool).pending == %{}

    :ok = :gen_tcp.send(server, "x")
    assert_receive {:tcp, ^socket, "x"}, 1_000
  end

  test "a caller killed between the transfer and the commit leaves no socket", ctx do
    {pid, {_, _}} =
      caller(fn ->
        http = connect(ctx)
        UpstreamPool.offer(ctx.pool, @key, http)
      end)

    server = accept(ctx)
    assert [{@key, http, _, _}] = Map.values(:sys.get_state(ctx.pool).pending)
    assert owner(HTTP.get_socket(http)) == ctx.pool
    assert {:error, :timeout} = :gen_tcp.recv(server, 0, 20)

    Process.exit(pid, :kill)
    assert_closed(ctx, server)
  end

  @tag handoff_ms: 50
  test "a check-in without a commit ends after the handoff time", ctx do
    http = connect(ctx)
    server = accept(ctx)
    {pool, ref} = UpstreamPool.offer(ctx.pool, @key, http)
    assert_closed(ctx, server)
    # A commit that comes too late does not bring the closed socket back.
    GenServer.cast(pool, {:commit, ref})
    assert :sys.get_state(ctx.pool).idle == %{}
  end

  test "unread bytes stop a check-in", ctx do
    {:ok, http} = HTTP.set_mode(connect(ctx), :passive)
    server = accept(ctx)
    :ok = :gen_tcp.send(server, "HTTP/1.1 200 OK\r\n\r\nevil")
    Process.sleep(50)
    assert UpstreamPool.offer(ctx.pool, @key, http) == nil
    assert_closed(ctx, server)
  end

  test "bytes that arrive during a checkout never reach the next request", ctx do
    {_, server} = idle(ctx)
    assert {_, _, http} = reserved = UpstreamPool.reserve(ctx.pool, @key)
    # The socket is passive now, so these bytes give no message.
    :ok = :gen_tcp.send(server, "HTTP/1.1 200 OK\r\ncontent-length: 4\r\n\r\nevil")
    Process.sleep(50)
    assert UpstreamPool.claim(reserved) == nil
    socket = HTTP.get_socket(http)
    refute_receive {:tcp, ^socket, _}, 20
    assert_closed(ctx, server)
  end

  test "a server that closes during a checkout ends the connection", ctx do
    {socket, server} = idle(ctx)
    reserved = UpstreamPool.reserve(ctx.pool, @key)
    :ok = :gen_tcp.close(server)
    Process.sleep(50)
    assert UpstreamPool.claim(reserved) == nil
    assert Port.info(socket) == nil
  end

  test "a checkout that times out leaves no socket with the caller or the pool", ctx do
    {socket, server} = idle(ctx)
    :ok = :sys.suspend(ctx.pool)
    assert UpstreamPool.checkout(ctx.pool, @key, 20) == nil
    :ok = :sys.resume(ctx.pool)
    assert_closed(ctx, server)
    assert Port.info(socket) == nil
  end

  test "a claim that times out closes the socket", ctx do
    {socket, server} = idle(ctx)
    reserved = UpstreamPool.reserve(ctx.pool, @key)
    :ok = :sys.suspend(ctx.pool)
    assert UpstreamPool.claim(reserved, 20) == nil
    assert Port.info(socket) == nil
    # The pool reads the late claim now and must not fail on it.
    :ok = :sys.resume(ctx.pool)
    assert_closed(ctx, server)
    assert Process.alive?(ctx.pool)
  end

  test "a caller killed with a reservation leaves no socket", ctx do
    {_, server} = idle(ctx)
    {pid, {_, _, _}} = caller(fn -> UpstreamPool.reserve(ctx.pool, @key) end)
    assert {:error, :timeout} = :gen_tcp.recv(server, 0, 20)
    Process.exit(pid, :kill)
    assert_closed(ctx, server)
  end
end
