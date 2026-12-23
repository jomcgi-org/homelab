defmodule Mesh.Router do
  use Plug.Router
  alias Mesh.{MCP, Runtime}

  plug(:match)
  plug(:dispatch)

  @impl Plug
  def call(conn, opts), do: super(put_private(conn, :mesh, opts), opts)

  get "/healthz" do
    json(conn, {200, %{status: "ok"}})
  end

  post "/mcp" do
    opts = conn.private.mesh

    if opts[:config].wedges.coordination.enabled do
      with {:ok, credential} <- credential(conn),
           {:ok, principal, epoch} <- Runtime.verify_caller_with_epoch(credential, opts),
           {:ok, body, conn} <-
             read_body(conn, length: opts[:config].limits.max_payload_bytes + 65_536),
           {:ok, request} <- Jason.decode(body) do
        json(conn, MCP.handle(request, principal, Keyword.put(opts, :session_epoch, epoch)))
      else
        {:more, _, conn} ->
          json(conn, MCP.error(nil, :overloaded))

        {:error, %Jason.DecodeError{}} ->
          json(conn, MCP.error(nil, :parse_error))

        {:error, reason} when reason in [:unauthorized, :unavailable] ->
          json(conn, MCP.error(nil, reason))

        _ ->
          json(conn, MCP.error(nil, :invalid_request))
      end
    else
      json(conn, MCP.error(nil, :not_found))
    end
  end

  match _ do
    json(conn, MCP.error(nil, :not_found))
  end

  # No JWT belongs in the application Authorization header on this control endpoint.
  defp credential(conn) do
    with false <-
           Enum.any?(
             get_req_header(conn, "authorization"),
             &Regex.match?(~r/^Bearer\s+[^.\s]+\.[^.\s]+\.[^.\s]*$/i, &1)
           ),
         ["Bearer " <> token] <- get_req_header(conn, "x-mesh-authorization"),
         true <- Regex.match?(~r/^[^\s,]+$/, token) do
      {:ok, token}
    else
      _ -> {:error, :unauthorized}
    end
  end

  defp json(conn, {status, nil}), do: send_resp(conn, status, "")

  defp json(conn, {status, body}),
    do:
      conn |> put_resp_content_type("application/json") |> send_resp(status, Jason.encode!(body))
end
