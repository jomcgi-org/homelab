defmodule Mesh.Store.Scram do
  @moduledoc """
  The client side of SCRAM-SHA-256 (RFC 5802, RFC 7677) without channel binding.

  Passwords go into the key derivation as they are. PostgreSQL applies SASLprep
  first, which does not change an ASCII password.
  """

  @mechanism "SCRAM-SHA-256"
  # The server picks the count before it proves anything, so bound its cost.
  @iterations 4_096..1_000_000

  @spec mechanism() :: String.t()
  def mechanism, do: @mechanism

  @spec nonce() :: String.t()
  def nonce, do: Base.encode64(:crypto.strong_rand_bytes(18))

  @doc "PostgreSQL takes the user from the startup message and ignores this one."
  @spec client_first_bare(String.t(), String.t()) :: String.t()
  def client_first_bare(nonce, user \\ ""), do: "n=" <> user <> ",r=" <> nonce

  @doc """
  Answer the server challenge. The result holds the client-final message and the
  signature that only a server with the stored verifier can return.
  """
  @spec client_final(String.t(), String.t(), String.t(), String.t()) ::
          {:ok, String.t(), binary()} | {:error, :authentication_failed}
  def client_final(password, nonce, server_first, user \\ "") do
    with ["r=" <> combined, "s=" <> salt, "i=" <> count] <- String.split(server_first, ","),
         true <- String.starts_with?(combined, nonce) and byte_size(combined) > byte_size(nonce),
         {:ok, salt} when salt != "" <- Base.decode64(salt),
         # Do not parse an integer of unbounded length.
         true <- byte_size(count) <= 7,
         {count, ""} when count in @iterations <- Integer.parse(count) do
      without_proof = "c=biws,r=" <> combined
      message = Enum.join([client_first_bare(nonce, user), server_first, without_proof], ",")

      salted = :crypto.pbkdf2_hmac(:sha256, password, salt, count, 32)
      client_key = hmac(salted, "Client Key")
      signature = hmac(:crypto.hash(:sha256, client_key), message)
      proof = Base.encode64(:crypto.exor(client_key, signature))

      {:ok, without_proof <> ",p=" <> proof, hmac(hmac(salted, "Server Key"), message)}
    else
      _ -> {:error, :authentication_failed}
    end
  end

  @spec verify_server(String.t(), binary()) :: :ok | {:error, :authentication_failed}
  def verify_server(server_final, expected) do
    with "v=" <> encoded <- server_final,
         {:ok, signature} <- Base.decode64(encoded),
         true <- Plug.Crypto.secure_compare(signature, expected) do
      :ok
    else
      _ -> {:error, :authentication_failed}
    end
  end

  defp hmac(key, data), do: :crypto.mac(:hmac, :sha256, key, data)
end
