defmodule Mesh.ReplyToken do
  @moduledoc """
  Authenticated, opaque reply addresses. Expiry uses Unix seconds.
  The origin session owns consumption and payload-hash retry checks.
  """
  alias Mesh.{Keys, Principal}

  @ids [:tenant_id, :origin_id, :origin_actor_uid, :ask_id, :replier_actor_id, :replier_actor_uid]
  @nonce_bytes 12
  @tag_bytes 16

  @spec mint(map(), keyword()) ::
          {:ok, String.t()} | {:error, :invalid_claims | :keys_unavailable}
  def mint(claims, opts \\ []) do
    with {:ok, claims} <- normalize(claims) do
      {kid, key} = Keys.current_key(:reply_token, keys(opts))
      nonce = :crypto.strong_rand_bytes(@nonce_bytes)

      {ciphertext, tag} =
        :crypto.crypto_one_time_aead(
          :aes_256_gcm,
          key,
          nonce,
          Jason.encode!(claims),
          aad(kid),
          @tag_bytes,
          true
        )

      envelope = <<byte_size(kid), kid::binary, nonce::binary, tag::binary, ciphertext::binary>>
      {:ok, Base.url_encode64(envelope, padding: false)}
    end
  catch
    :exit, _ -> {:error, :keys_unavailable}
  end

  @spec verify(String.t(), Principal.t(), keyword()) ::
          {:ok, map()}
          | {:error, :invalid_token | :expired | :unauthorized_caller | :cross_tenant}
  def verify(token, caller, opts \\ [])

  def verify(token, %Principal{} = caller, opts) when is_binary(token) do
    with {:ok,
          <<size, kid::binary-size(size), nonce::binary-size(@nonce_bytes),
            tag::binary-size(@tag_bytes),
            ciphertext::binary>> = raw} <-
           Base.url_decode64(token, padding: false),
         true <- Base.url_encode64(raw, padding: false) == token,
         {:ok, key} <- Keys.get_key(:reply_token, kid, keys(opts)),
         plaintext when is_binary(plaintext) <-
           :crypto.crypto_one_time_aead(
             :aes_256_gcm,
             key,
             nonce,
             ciphertext,
             aad(kid),
             tag,
             false
           ),
         {:ok, payload} <- Jason.decode(plaintext),
         {:ok, claims} <- normalize(payload) do
      cond do
        claims.tenant_id != caller.tenant_id ->
          {:error, :cross_tenant}

        claims.expiry <= System.system_time(:second) or Principal.expired?(caller) ->
          {:error, :expired}

        claims.replier_actor_id != caller.actor_id or
            claims.replier_actor_uid != Principal.actor_uid(caller) ->
          {:error, :unauthorized_caller}

        true ->
          {:ok, claims}
      end
    else
      _ -> {:error, :invalid_token}
    end
  catch
    :exit, _ -> {:error, :invalid_token}
  end

  def verify(_, _, _), do: {:error, :invalid_token}

  defp keys(opts), do: Keyword.get(opts, :keys_server, Keyword.get(opts, :keys, Keys))
  defp aad(kid), do: "mesh-reply-token-v1:" <> kid

  defp normalize(input) when is_map(input) do
    ids = Map.new(@ids, &{&1, Map.get(input, &1, Map.get(input, Atom.to_string(&1)))})
    expiry = Map.get(input, :expiry, Map.get(input, "expiry"))
    expiry = if is_struct(expiry, DateTime), do: DateTime.to_unix(expiry), else: expiry

    hop = Map.get(input, :hop_count, Map.get(input, "hop_count"))

    if (is_nil(hop) or (is_integer(hop) and hop >= 0)) and is_integer(expiry) and
         Enum.all?(Map.values(ids), &(is_binary(&1) and &1 != "" and String.valid?(&1))) do
      ids = if is_nil(hop), do: ids, else: Map.put(ids, :hop_count, hop)
      {:ok, Map.put(ids, :expiry, expiry)}
    else
      {:error, :invalid_claims}
    end
  end

  defp normalize(_), do: {:error, :invalid_claims}
end
