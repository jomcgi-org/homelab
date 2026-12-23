defmodule Mesh.Store.PgWire do
  @moduledoc """
  PostgreSQL v3 simple queries over a private TCP connection. The caller owns
  the socket and serializes requests. Use only on a trusted network or inside
  a secure tunnel. This client supports trust and cleartext authentication.
  """

  @timeout 5_000
  @type socket :: :gen_tcp.socket()

  @spec connect(String.t() | keyword() | map()) :: {:ok, socket()} | {:error, term()}
  def connect(dsn) when is_binary(dsn) do
    with {:ok, uri} <- URI.new(dsn),
         %{scheme: scheme, host: host, userinfo: credentials, path: "/" <> db}
         when scheme in ["postgres", "postgresql"] and is_binary(credentials) <- uri,
         mode when mode in [nil, "disable"] <- URI.decode_query(uri.query || "")["sslmode"] do
      [user | password] = String.split(credentials, ":", parts: 2)

      connect(
        host: host,
        port: uri.port || 5432,
        user: URI.decode(user),
        password: if(password != [], do: URI.decode(hd(password))),
        database: URI.decode(db)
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

    if Enum.all?([host, user, db], &text?/1) and port in 1..65_535 and
         (is_nil(password) or text?(password)) do
      family = if String.contains?(host, ":"), do: :inet6, else: :inet
      flags = [:binary, family, active: false, packet: :raw, send_timeout: @timeout]

      with {:ok, socket} <- :gen_tcp.connect(String.to_charlist(host), port, flags, @timeout) do
        startup = [
          <<3::16, 0::16>>, "user\0", user, 0, "database\0", db, 0, "client_encoding\0UTF8\0\0"
        ]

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

  defp text?(value) do
    is_binary(value) and value != "" and String.valid?(value) and
      not String.contains?(value, <<0>>)
  end

  defp authenticate(socket, password) do
    case packet(socket) do
      {:ok, ?R, <<0::32>>} ->
        case receive_result(socket, {:ok, []}) do
          {:ok, []} -> :ok
          error -> error
        end

      {:ok, ?R, <<3::32>>} when is_binary(password) ->
        with :ok <- send_packet(socket, ?p, [password, 0]), do: authenticate(socket, nil)

      {:ok, ?R, _} -> {:error, :unsupported_authentication}
      {:ok, ?E, body} -> server_error(body)
      {:ok, ?N, _} -> authenticate(socket, password)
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
    do: :gen_tcp.send(socket, [tag, <<IO.iodata_length(body) + 4::32>>, body])

  defp packet(socket) do
    case :gen_tcp.recv(socket, 5, @timeout) do
      {:ok, <<tag, 4::32>>} ->
        {:ok, tag, ""}

      {:ok, <<tag, size::32>>} when size in 5..67_108_864 ->
        with {:ok, body} <- :gen_tcp.recv(socket, size - 4, @timeout), do: {:ok, tag, body}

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
  def close(socket), do: :gen_tcp.close(socket)
end
