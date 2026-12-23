defmodule Mesh.Ingress.Browser do
  @moduledoc "Browser checks on the external request, before any upstream header rewrites."
  alias Mesh.Ingress.Headers

  @spec check_origin(String.t(), Headers.t(), atom() | String.t(), String.t(), integer() | nil) ::
          :ok | {:error, :invalid_origin}
  def check_origin(method, headers, scheme, host, port) do
    if unsafe_method?(method) or websocket_upgrade?(method, headers) do
      scheme = to_string(scheme)
      default = %{"http" => 80, "https" => 443}[scheme]
      effective = port || default
      origin = "#{scheme}://#{host}"

      # Compare serialized origins. A permissive URL parser can discard userinfo,
      # paths or fragments, none of which are legal in an Origin field.
      with true <- default != nil and effective in 1..65_535,
           [value] <- Headers.values(headers, "origin"),
           true <- value == "#{origin}:#{effective}" or (effective == default and value == origin) do
        :ok
      else
        _ -> {:error, :invalid_origin}
      end
    else
      :ok
    end
  end

  def websocket_upgrade?("CONNECT", _), do: true

  def websocket_upgrade?("GET", headers) do
    Enum.any?(Headers.values(headers, "upgrade"), fn value ->
      Enum.any?(
        String.split(value, ","),
        &(String.downcase(String.trim(&1), :ascii) == "websocket")
      )
    end)
  end

  def websocket_upgrade?(_, _), do: false

  def unsafe_method?(method), do: method not in ["GET", "HEAD", "OPTIONS", "CONNECT"]

  @spec extract_mesh_cookie(Headers.t(), keyword()) ::
          {:ok, {String.t(), String.t()} | nil} | {:error, :duplicate_mesh_cookie}
  def extract_mesh_cookie(headers, opts \\ []) do
    cookies =
      for header <- Headers.values(headers, "cookie"),
          pair <- String.split(header, ";"),
          [name, value] = String.split(String.trim(pair), "=", parts: 2) |> cookie_parts(),
          Headers.mesh_cookie?(name),
          do: {String.trim(name), value}

    case cookies do
      [] ->
        {:ok, nil}

      [{"__Host-mesh-session", _} = pair] ->
        {:ok, pair}

      [{"__Host-mesh-embed-session", _} = pair] ->
        if opts[:allow_iframe_embed], do: {:ok, pair}, else: {:ok, nil}

      [_] ->
        {:ok, nil}

      _ ->
        {:error, :duplicate_mesh_cookie}
    end
  end

  defp cookie_parts([name]), do: [name, ""]
  defp cookie_parts(parts), do: parts

  def wake_click_required?(headers) do
    Enum.any?(Headers.values(headers, "sec-fetch-site"), &(&1 not in ["same-origin", "none"]))
  end

  def iframe_csp(%{allow_iframe_embed: true, frame_ancestors: [_ | _] = ancestors}) do
    if Enum.all?(ancestors, &Regex.match?(~r/\A[^\s;,\x00-\x1f\x7f]+\z/, &1)),
      do: "frame-ancestors " <> Enum.join(ancestors, " "),
      else: "frame-ancestors 'none'"
  end

  def iframe_csp(_), do: "frame-ancestors 'none'"
end
