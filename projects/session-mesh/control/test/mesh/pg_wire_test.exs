defmodule Mesh.PgWireTest do
  use ExUnit.Case, async: true
  alias Mesh.Store.{PgWire, Scram}

  @moduletag :capture_log
  @wait 5_000
  @curve [key: {:namedCurve, :secp256r1}, digest: :sha256]
  @ssl_request <<8::32, 80_877_103::32>>
  @password "pencil"

  # RFC 7677, section 3.
  @nonce "rOprNGfwEbeRWgbNEkqO"
  @server_nonce @nonce <> "%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0"
  @salt "W22ZaJ0SNY7soEsUEjb6gQ=="

  describe "connection string" do
    test "no sslmode and disable start in plain TCP" do
      for query <- ["", "?sslmode=disable", "?application_name=mesh"] do
        {port, server} = server(fn io -> startup(io) && ready(io) end)
        assert {:ok, {:tcp, _} = socket} = PgWire.connect(dsn(port, query))
        assert :ok = PgWire.close(socket)
        Task.await(server)
      end
    end

    test "prefer continues in plain TCP if the server refuses TLS" do
      {port, server} = server(fn io -> refuse_tls(io) && startup(io) && ready(io) end)
      assert {:ok, {:tcp, _} = socket} = PgWire.connect(dsn(port, "?sslmode=prefer"))
      assert :ok = PgWire.close(socket)
      Task.await(server)
    end

    test "the other modes send nothing to a server that refuses TLS" do
      for mode <- ["require", "verify-ca&sslrootcert=/ca.pem", "verify-full&sslrootcert=/ca.pem"] do
        {port, server} =
          server(fn {_, socket} = io ->
            refuse_tls(io)
            assert {:error, :closed} = :gen_tcp.recv(socket, 0, @wait)
          end)

        assert {:error, :tls_refused} = PgWire.connect(dsn(port, "?sslmode=" <> mode))
        Task.await(server)
      end
    end

    test "invalid TLS settings fail before a connection starts" do
      for query <- [
            "sslmode=allow",
            "sslmode=",
            "sslmode=REQUIRE",
            "sslmode=verify-ca",
            "sslmode=require&sslrootcert=",
            "sslmode=require&sslrootcert=%00",
            "sslmode=%zz"
          ],
          do: assert({:error, :invalid_dsn} = PgWire.connect(dsn(1, "?" <> query)))
    end

    test "credentials are percent-decoded and keep a literal plus sign" do
      {port, server} =
        server(fn io ->
          startup = startup(io)
          assert startup =~ "user\0me@x+y\0"
          assert startup =~ "database\0my+db\0"
          auth(io, <<3::32>>)
          assert {?p, "a+b%:@é\0"} = message(io)
          ready(io)
        end)

      dsn = "postgres://me%40x+y:a+b%25%3A%40%C3%A9@127.0.0.1:#{port}/my%2Bdb"
      assert {:ok, socket} = PgWire.connect(dsn)
      PgWire.close(socket)
      Task.await(server)
    end
  end

  describe "TLS" do
    @describetag :tmp_dir

    setup %{tmp_dir: dir} do
      # Keep CA files on disk for the VM lifetime so concurrent :ssl.clear_pem_cache/0
      # calls in async tests do not hit :enoent in :ssl_manager.refresh_trusted_db.
      dir = Path.expand(dir)
      root = :public_key.pkix_test_root_cert(~c"Mesh Test CA", @curve)
      other = :public_key.pkix_test_root_cert(~c"Other CA", @curve)
      %{root: root, ca: write_ca(dir, "ca+1.pem", root), other_ca: write_ca(dir, "other.pem", other)}
    end

    test "each mode checks what its name says", ctx do
      named = issue(ctx.root, dNSName: ~c"localhost")
      address = issue(ctx.root, iPAddress: <<127, 0, 0, 1>>)

      for {cert, host, query, expected} <- [
            {named, "127.0.0.1", "prefer", :ok},
            {named, "127.0.0.1", "require", :ok},
            {named, "127.0.0.1", "require&sslrootcert=" <> ctx.ca, :ok},
            {named, "127.0.0.1", "verify-ca&sslrootcert=" <> ctx.ca, :ok},
            {named, "localhost", "verify-full&sslrootcert=" <> ctx.ca, :ok},
            {address, "127.0.0.1", "verify-full&sslrootcert=" <> ctx.ca, :ok},
            # The certificate names another host.
            {named, "127.0.0.1", "verify-full&sslrootcert=" <> ctx.ca, :error},
            {address, "localhost", "verify-full&sslrootcert=" <> ctx.ca, :error},
            # Another CA signed the certificate. An explicit CA always counts.
            {named, "localhost", "prefer&sslrootcert=" <> ctx.other_ca, :error},
            {named, "localhost", "require&sslrootcert=" <> ctx.other_ca, :error},
            {named, "localhost", "verify-ca&sslrootcert=" <> ctx.other_ca, :error},
            {named, "localhost", "verify-full&sslrootcert=" <> ctx.other_ca, :error},
            # The system CAs do not know the test CA.
            {named, "localhost", "verify-full", :error},
            {named, "localhost", "verify-ca&sslrootcert=/missing.pem", :error}
          ] do
        {port, server} = server(&tls_server(&1, cert))
        result = PgWire.connect("postgres://mesh@#{host}:#{port}/mesh?sslmode=#{query}")

        case expected do
          :ok ->
            assert {:ok, {:ssl, _} = socket} = result, "#{host} #{query}: #{inspect(result)}"
            assert {:ok, [["1"]]} = PgWire.query(socket, "SELECT 1")
            assert :ok = PgWire.close(socket)
            assert :served = Task.await(server)

          :error ->
            assert {:error, _} = result, "#{host} #{query} connected"
            assert :rejected = Task.await(server)
        end
      end
    end

    test "plain bytes after the TLS answer are not read as PostgreSQL messages" do
      {port, server} =
        server(fn {_, socket} ->
          assert {:ok, @ssl_request} = :gen_tcp.recv(socket, 8, @wait)
          :ok = :gen_tcp.send(socket, ["S", ready_frames()])
        end)

      assert {:error, _} = PgWire.connect(dsn(port, "?sslmode=require"))
      Task.await(server)
    end
  end

  describe "SCRAM-SHA-256" do
    test "matches the RFC 7677 exchange" do
      challenge = "r=#{@server_nonce},s=#{@salt},i=4096"
      assert {:ok, final, signature} = Scram.client_final(@password, @nonce, challenge, "user")
      assert final == "c=biws,r=#{@server_nonce},p=dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ="
      assert :ok = Scram.verify_server("v=6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=", signature)

      for bad <- [
            "v=" <> Base.encode64(<<0::256>>),
            "v=6rri",
            "v=",
            "v=!",
            "e=invalid-proof",
            ""
          ],
          do: assert({:error, :authentication_failed} = Scram.verify_server(bad, signature))
    end

    test "rejects a malformed or expensive challenge" do
      for challenge <- [
            "",
            "r=#{@nonce},s=#{@salt},i=4096",
            "r=x#{@server_nonce},s=#{@salt},i=4096",
            "r=#{@server_nonce},s=,i=4096",
            "r=#{@server_nonce},s=!,i=4096",
            "r=#{@server_nonce},s=#{@salt}",
            "r=#{@server_nonce},s=#{@salt},i=",
            "r=#{@server_nonce},s=#{@salt},i=4096x",
            "r=#{@server_nonce},s=#{@salt},i=-4096",
            "r=#{@server_nonce},s=#{@salt},i=4095",
            "r=#{@server_nonce},s=#{@salt},i=1000001",
            "r=#{@server_nonce},s=#{@salt},i=" <> String.duplicate("9", 100_000),
            "m=ext,r=#{@server_nonce},s=#{@salt},i=4096",
            "s=#{@salt},r=#{@server_nonce},i=4096"
          ],
          do: assert({:error, :authentication_failed} = Scram.client_final(@password, @nonce, challenge))
    end

    test "authenticates both sides" do
      {port, server} =
        server(fn io ->
          startup(io)
          signature = scram(io)
          auth(io, <<12::32, "v=", Base.encode64(signature)::binary>>)
          ready(io)
        end)

      assert {:ok, socket} = PgWire.connect(scram_dsn(port))
      PgWire.close(socket)
      Task.await(server)
    end

    test "rejects a server that does not prove the password" do
      for finish <- [
            fn signature ->
              forged = :crypto.exor(signature, <<1::256>>)
              frame(<<12::32, "v=", Base.encode64(forged)::binary>>)
            end,
            # AuthenticationOk without the server signature.
            fn _ -> [] end
          ] do
        {port, server} =
          server(fn {transport, socket} = io ->
            startup(io)
            # One write, because the client closes at the first bad message.
            :ok = transport.send(socket, [finish.(scram(io)), ready_frames()])
          end)

        assert {:error, :authentication_failed} = PgWire.connect(scram_dsn(port))
        Task.await(server)
      end
    end

    test "sends no proof for a foreign nonce or an excessive iteration count" do
      for challenge <- [
            fn _ -> "r=#{@server_nonce},s=#{@salt},i=4096" end,
            fn nonce -> "r=#{nonce}server,s=#{@salt},i=1000001" end
          ] do
        {port, server} =
          server(fn {transport, socket} = io ->
            startup(io)
            nonce = scram_nonce(io)
            auth(io, <<11::32, challenge.(nonce)::binary>>)
            assert {:error, :closed} = transport.recv(socket, 0, @wait)
          end)

        assert {:error, :authentication_failed} = PgWire.connect(scram_dsn(port))
        Task.await(server)
      end
    end

    test "needs a password and a known mechanism" do
      for {credentials, mechanisms} <- [
            {"mesh", "SCRAM-SHA-256\0\0"},
            {"mesh:pencil", "SCRAM-SHA-256-PLUS\0\0"},
            {"mesh:pencil", "\0"}
          ] do
        {port, server} =
          server(fn {transport, socket} = io ->
            startup(io)
            auth(io, <<10::32, mechanisms::binary>>)
            assert {:error, :closed} = transport.recv(socket, 0, @wait)
          end)

        assert {:error, :unsupported_authentication} =
                 PgWire.connect("postgres://#{credentials}@127.0.0.1:#{port}/mesh")

        Task.await(server)
      end

      assert {:error, :invalid_dsn} = PgWire.connect("postgres://mesh:@127.0.0.1:1/mesh")
    end
  end

  defp dsn(port, query), do: "postgres://mesh@127.0.0.1:#{port}/mesh#{query}"
  defp scram_dsn(port), do: "postgres://mesh:#{@password}@127.0.0.1:#{port}/mesh"

  # Serve one connection. Then wait for the client to close it.
  defp server(fun) do
    {:ok, listener} = :gen_tcp.listen(0, [:binary, active: false, ip: {127, 0, 0, 1}])
    {:ok, port} = :inet.port(listener)

    task =
      Task.async(fn ->
        case :gen_tcp.accept(listener, @wait) do
          {:ok, socket} ->
            result = fun.({:gen_tcp, socket})
            _ = :gen_tcp.recv(socket, 0, @wait)
            result

          # An executor without system CAs fails before the client connects.
          {:error, :timeout} ->
            :rejected
        end
      end)

    {port, task}
  end

  defp refuse_tls({_, socket}) do
    assert {:ok, @ssl_request} = :gen_tcp.recv(socket, 8, @wait)
    :ok = :gen_tcp.send(socket, "N")
  end

  defp tls_server({_, tcp}, cert) do
    # A client with a bad option closes the connection before the handshake.
    with {:ok, @ssl_request} <- :gen_tcp.recv(tcp, 8, @wait),
         :ok <- :gen_tcp.send(tcp, "S"),
         {:ok, socket} <- :ssl.handshake(tcp, cert, @wait) do
      io = {:ssl, socket}
      startup(io)
      ready(io)
      assert {?Q, "SELECT 1\0"} = message(io)
      :ok = :ssl.send(socket, ["D", <<11::32, 1::16, 1::32>>, "1", "Z", <<5::32>>, "I"])
      assert {:error, :closed} = :ssl.recv(socket, 0, @wait)
      :served
    else
      {:error, _} -> :rejected
    end
  end

  defp startup({transport, socket}) do
    {:ok, <<size::32>>} = transport.recv(socket, 4, @wait)
    {:ok, <<3::16, 0::16, params::binary>>} = transport.recv(socket, size - 4, @wait)
    params
  end

  defp message({transport, socket}) do
    case transport.recv(socket, 5, @wait) do
      {:ok, <<tag, 4::32>>} ->
        {tag, ""}

      {:ok, <<tag, size::32>>} ->
        {:ok, body} = transport.recv(socket, size - 4, @wait)
        {tag, body}
    end
  end

  defp auth({transport, socket}, body),
    do: :ok = transport.send(socket, frame(body))

  defp ready({transport, socket}), do: :ok = transport.send(socket, ready_frames())
  defp frame(body), do: ["R", <<byte_size(body) + 4::32>>, body]
  defp ready_frames, do: [frame(<<0::32>>), "Z", <<5::32>>, "I"]

  defp scram_nonce(io) do
    auth(io, <<10::32, "SCRAM-SHA-256-PLUS\0SCRAM-SHA-256\0\0">>)
    assert {?p, <<"SCRAM-SHA-256\0", size::32, first::binary-size(size)>>} = message(io)
    assert "n,,n=,r=" <> nonce = first
    assert byte_size(nonce) == 24
    nonce
  end

  # Check the client proof as RFC 5802 describes, and return the server signature.
  defp scram(io) do
    nonce = scram_nonce(io)
    challenge = "r=#{nonce}server,s=#{@salt},i=4096"
    auth(io, <<11::32, challenge::binary>>)
    assert {?p, response} = message(io)
    assert [final, proof] = String.split(response, ",p=")
    assert final == "c=biws,r=#{nonce}server"

    hmac = &:crypto.mac(:hmac, :sha256, &1, &2)
    salted = :crypto.pbkdf2_hmac(:sha256, @password, Base.decode64!(@salt), 4096, 32)
    stored = :crypto.hash(:sha256, hmac.(salted, "Client Key"))
    transcript = "n=,r=#{nonce},#{challenge},#{final}"
    client_key = :crypto.exor(Base.decode64!(proof), hmac.(stored, transcript))
    assert :crypto.hash(:sha256, client_key) == stored
    hmac.(hmac.(salted, "Server Key"), transcript)
  end

  defp issue(root, names) do
    san = {:Extension, {2, 5, 29, 17}, false, names}
    leaf = :public_key.pkix_test_data(%{root: root, peer: [extensions: [san]] ++ @curve})
    [cert: leaf[:cert], key: leaf[:key]]
  end

  defp write_ca(dir, name, root) do
    path = Path.join(dir, name)
    File.write!(path, :public_key.pem_encode([{:Certificate, root.cert, :not_encrypted}]))
    path
  end
end
