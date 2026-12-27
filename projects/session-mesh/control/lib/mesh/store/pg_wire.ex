defmodule Mesh.Store.PgWire do
  @moduledoc """
  PostgreSQL v3 simple queries over one TCP or TLS connection. The caller owns
  the socket and serializes requests.

  `sslmode` in the connection string selects the transport:

  | `sslmode` | Transport |
  | --- | --- |
  | none, `disable` | Plain TCP. Use it only on a trusted network. |
  | `prefer` | TLS, or plain TCP if the server refuses TLS |
  | `require` | TLS. The certificate is checked only if `sslrootcert` is set. |
  | `verify-ca` | TLS with a certificate from the CA in `sslrootcert` |
  | `verify-full` | As `verify-ca`, and the certificate must name the host. Without `sslrootcert`, the system CAs apply. |

  The client supports trust, cleartext and SCRAM-SHA-256 authentication.
  """

  alias Mesh.Store.Scram

  @timeout 5_000
  @ssl_request <<8::32, 80_877_103::32>>
  @type socket :: {:tcp, :gen_tcp.socket()} | {:ssl, :ssl.sslsocket()}

  @spec connect(String.t() | keyword() | map()) :: {:ok, socket()} | {:error, term()}
  def connect(dsn) when is_binary(dsn) do
    with {:ok, uri} <- URI.new(dsn),
         %{scheme: scheme, host: host, userinfo: credentials, path: "/" <> db}
         when scheme in ["postgres", "postgresql"] and is_binary(credentials) <- uri do
      [user | password] = String.split(credentials, ":", parts: 2)
      # As in libpq, "+" is a literal character in every part of the string.
      query = URI.decode_query(uri.query || "", %{}, :rfc3986)

      connect(
        host: host,
        port: uri.port || 5432,
        user: URI.decode(user),
        password: if(password != [], do: URI.decode(hd(password))),
        database: URI.decode(db),
        sslmode: query["sslmode"],
        sslrootcert: query["sslrootcert"]
      )
    else
      _ -> {:error, :invalid_dsn}
    end
  rescue
    ArgumentError -> {:error, :invalid_dsn}
  end

  def connect(opts) when is_list(opts) or is_map(opts) do
    host = opts[:host] || "localhost"
    port = opts[:port] || 5432
    user = opts[:user] || opts[:username]
    db = opts[:database] || opts[:dbname] || opts[:db]
    password = opts[:password]
    ca = opts[:sslrootcert]

    if Enum.all?([host, user, db], &text?/1) and port in 1..65_535 and
         Enum.all?([password, ca], &(is_nil(&1) or text?(&1))) do
      family = if String.contains?(host, ":"), do: :inet6, else: :inet
      flags = [:binary, family, active: false, packet: :raw, send_timeout: @timeout]

      startup = [
        <<3::16, 0::16>>, "user\0", user, 0, "database\0", db, 0, "client_encoding\0UTF8\0\0"
      ]

      with {:ok, tls} <- tls(opts[:sslmode], ca, host),
           {:ok, tcp} <- :gen_tcp.connect(String.to_charlist(host), port, flags, @timeout),
           {:ok, socket} <- negotiate(tcp, tls) do
        with :ok <- send_packet(socket, [], startup),
             :ok <- authenticate(socket, password) do
          {:ok, socket}
        else
          error ->
            close(socket)
            error
        end
      end
    else
      {:error, :invalid_dsn}
    end
  end

  def connect(_), do: {:error, :invalid_dsn}

  defp tls(mode, _, _) when mode in [nil, "disable"], do: {:ok, :disable}
  defp tls("prefer", ca, host), do: {:ok, {:prefer, encrypt(ca, host)}}
  defp tls("require", ca, host), do: {:ok, {:require, encrypt(ca, host)}}
  defp tls("verify-ca", ca, host) when ca != nil, do: {:ok, {:require, encrypt(ca, host)}}

  defp tls("verify-full", ca, host) do
    with {:ok, trust} <- trust(ca) do
      match = :public_key.pkix_verify_hostname_match_fun(:https)
      identity = [customize_hostname_check: [match_fun: match]] ++ server_name(host)
      {:ok, {:require, [verify: :verify_peer, reuse_sessions: false] ++ trust ++ identity}}
    end
  end

  defp tls(_, _, _), do: {:error, :invalid_dsn}

  # As in libpq, a root certificate is never ignored, also in the weaker modes.
  defp encrypt(nil, host), do: [verify: :verify_none] ++ server_name(host)

  # OTP checks the host name against the SNI value. `:disable` turns off both.
  defp encrypt(ca, _) do
    [
      verify: :verify_peer,
      cacertfile: ca,
      server_name_indication: :disable,
      # A resumed TLS 1.2 session would skip the check against a rotated CA.
      reuse_sessions: false
    ]
  end

  defp trust(nil) do
    {:ok, [cacerts: :public_key.cacerts_get()]}
  rescue
    _ -> {:error, :missing_system_cacerts}
  end

  defp trust(ca), do: {:ok, [cacertfile: ca]}

  # SNI cannot hold an address. Without the option, OTP checks the certificate
  # against the peer address of the socket.
  defp server_name(host) do
    name = String.to_charlist(host)

    case :inet.parse_address(name) do
      {:ok, _} -> []
      _ -> [server_name_indication: name]
    end
  end

  defp negotiate(tcp, :disable), do: {:ok, {:tcp, tcp}}

  defp negotiate(tcp, {mode, opts}) do
    with :ok <- :gen_tcp.send(tcp, @ssl_request),
         {:ok, answer} <- :gen_tcp.recv(tcp, 1, @timeout),
         {:ok, socket} <- upgrade(answer, mode, tcp, opts) do
      {:ok, socket}
    else
      error ->
        :gen_tcp.close(tcp)
        error
    end
  end

  defp upgrade("S", _, tcp, opts) do
    with {:ok, socket} <- :ssl.connect(tcp, opts, @timeout), do: {:ok, {:ssl, socket}}
  end

  defp upgrade("N", :prefer, tcp, _), do: {:ok, {:tcp, tcp}}
  defp upgrade("N", _, _, _), do: {:error, :tls_refused}
  defp upgrade(_, _, _, _), do: {:error, :unexpected_startup_message}

  defp text?(value) do
    is_binary(value) and value != "" and String.valid?(value) and
      not String.contains?(value, <<0>>)
  end

  defp authenticate(socket, password) do
    case auth_request(socket) do
      {:ok, <<0::32>>} ->
        ready(socket)

      {:ok, <<3::32>>} when is_binary(password) ->
        with :ok <- send_packet(socket, ?p, [password, 0]), do: authenticated(socket)

      {:ok, <<10::32, mechanisms::binary>>} when is_binary(password) ->
        if Scram.mechanism() in :binary.split(mechanisms, <<0>>, [:global]),
          do: scram(socket, password),
          else: {:error, :unsupported_authentication}

      {:ok, _} ->
        {:error, :unsupported_authentication}

      error ->
        error
    end
  end

  # The server must prove that it knows the password before AuthenticationOk.
  defp scram(socket, password) do
    nonce = Scram.nonce()
    first = "n,," <> Scram.client_first_bare(nonce)
    initial = [Scram.mechanism(), 0, <<byte_size(first)::32>>, first]

    with :ok <- send_packet(socket, ?p, initial),
         {:ok, <<11::32, challenge::binary>>} <- auth_request(socket),
         {:ok, final, signature} <- Scram.client_final(password, nonce, challenge),
         :ok <- send_packet(socket, ?p, final),
         {:ok, <<12::32, proof::binary>>} <- auth_request(socket),
         :ok <- Scram.verify_server(proof, signature) do
      authenticated(socket)
    else
      {:ok, _} -> {:error, :authentication_failed}
      error -> error
    end
  end

  defp authenticated(socket) do
    case auth_request(socket) do
      {:ok, <<0::32>>} -> ready(socket)
      {:ok, _} -> {:error, :unsupported_authentication}
      error -> error
    end
  end

  defp ready(socket) do
    with {:ok, _} <- receive_result(socket, {:ok, []}), do: :ok
  end

  defp auth_request(socket) do
    case packet(socket) do
      {:ok, ?R, body} -> {:ok, body}
      {:ok, ?E, body} -> server_error(body)
      {:ok, ?N, _} -> auth_request(socket)
      {:ok, _, _} -> {:error, :unexpected_startup_message}
      error -> error
    end
  end

  @spec query(socket(), String.t()) :: {:ok, [[String.t() | nil]]} | {:error, term()}
  def query(socket, sql) do
    if String.contains?(sql, <<0>>) do
      {:error, :invalid_query}
    else
      with :ok <- send_packet(socket, ?Q, [sql, 0]), do: receive_result(socket, {:ok, []})
    end
  end

  # Always drain ErrorResponse through ReadyForQuery before the next request.
  defp receive_result(socket, result) do
    case packet(socket) do
      {:ok, ?Z, <<_status>>} ->
        case result do
          {:ok, rows} -> {:ok, Enum.reverse(rows)}
          error -> error
        end

      {:ok, ?D, <<count::16, data::binary>>} ->
        with {:ok, rows} <- result,
             {:ok, row} <- columns(data, count, []) do
          receive_result(socket, {:ok, [row | rows]})
        end

      {:ok, ?E, body} ->
        receive_result(socket, server_error(body))

      {:ok, tag, _} when tag in [?T, ?C, ?I, ?S, ?K, ?N, ?A] ->
        receive_result(socket, result)

      {:ok, _, _} ->
        {:error, :unexpected_message}

      error ->
        error
    end
  end

  defp columns(<<>>, 0, values), do: {:ok, Enum.reverse(values)}

  defp columns(<<-1::signed-32, rest::binary>>, n, values) when n > 0,
    do: columns(rest, n - 1, [nil | values])

  defp columns(<<size::32, value::binary-size(size), rest::binary>>, n, values) when n > 0,
    do: columns(rest, n - 1, [value | values])

  defp columns(_, _, _), do: {:error, :invalid_row}

  # Return SQLSTATE only. Server diagnostics can include query data.
  defp server_error(body) do
    code =
      Enum.find_value(:binary.split(body, <<0>>, [:global]), fn
        <<?C, code::binary>> -> code
        _ -> nil
      end)

    {:error, {:postgres, code}}
  end

  defp send_packet(socket, tag, body),
    do: transmit(socket, [tag, <<IO.iodata_length(body) + 4::32>>, body])

  defp transmit({:tcp, socket}, data), do: :gen_tcp.send(socket, data)
  defp transmit({:ssl, socket}, data), do: :ssl.send(socket, data)

  defp read({:tcp, socket}, size), do: :gen_tcp.recv(socket, size, @timeout)
  defp read({:ssl, socket}, size), do: :ssl.recv(socket, size, @timeout)

  defp packet(socket) do
    case read(socket, 5) do
      {:ok, <<tag, 4::32>>} ->
        {:ok, tag, ""}

      {:ok, <<tag, size::32>>} when size in 5..67_108_864 ->
        with {:ok, body} <- read(socket, size - 4), do: {:ok, tag, body}

      {:ok, _} ->
        {:error, :invalid_packet}

      error ->
        error
    end
  end

  @spec quote_literal(binary()) :: String.t()
  def quote_literal(value) when is_binary(value) do
    if String.contains?(value, <<0>>) or not String.valid?(value),
      do: raise(ArgumentError, "invalid PostgreSQL text")

    escaped = value |> String.replace("\\", "\\\\") |> String.replace("'", "''")
    "E'" <> escaped <> "'"
  end

  @spec close(socket()) :: :ok
  def close({:tcp, socket}), do: :gen_tcp.close(socket)

  def close({:ssl, socket}) do
    _ = :ssl.close(socket)
    :ok
  end
end
