defmodule Mesh.ReplyTokenTest do
  use ExUnit.Case, async: true
  alias Mesh.{Keys, Principal, ReplyToken}

  setup do
    keys = start_supervised!({Keys, name: nil})

    {:ok, caller} =
      Principal.from_verified(%{
        tenant_id: "tenant",
        actor_id: "responder",
        zone: "worker",
        runtime_binding: %{actor_uid: "uid-r", activation_id: "run-1", runtime_ref: "rt"},
        expires_at: DateTime.add(DateTime.utc_now(), 300)
      })

    claims = %{
      tenant_id: caller.tenant_id,
      origin_id: "hidden-origin",
      origin_actor_uid: "uid-o",
      ask_id: "ask-1",
      replier_actor_id: caller.actor_id,
      replier_actor_uid: "uid-r",
      expiry: System.system_time(:second) + 120
    }

    %{keys: keys, opts: [keys_server: keys], caller: caller, claims: claims}
  end

  test "MESH-9 binds every claim, hides the origin, and uses a fresh nonce", %{
    claims: claims,
    caller: caller,
    opts: opts
  } do
    assert {:ok, first} = ReplyToken.mint(claims, opts)
    assert {:ok, second} = ReplyToken.mint(claims, opts)
    refute first == second
    assert first =~ ~r/^[a-zA-Z0-9_-]+$/
    raw = Base.url_decode64!(first, padding: false)
    assert :nomatch = :binary.match(raw, claims.origin_id)
    assert {:ok, ^claims} = ReplyToken.verify(first, caller, opts)
    restored = put_in(caller.runtime_binding.activation_id, "run-2")
    assert {:ok, ^claims} = ReplyToken.verify(second, restored, opts)
  end

  test "MESH-9 rejects malformed claims and missing bindings", %{claims: claims, opts: opts} do
    for key <- Map.keys(claims) do
      assert {:error, :invalid_claims} = ReplyToken.mint(Map.delete(claims, key), opts)
    end

    assert {:error, :invalid_claims} = ReplyToken.mint(%{claims | expiry: "tomorrow"}, opts)
    assert {:error, :invalid_claims} = ReplyToken.mint(%{claims | ask_id: ""}, opts)
  end

  test "MESH-1 and MESH-9 reject the wrong tenant, actor, UID, or expired credentials", %{
    claims: claims,
    caller: caller,
    opts: opts
  } do
    {:ok, token} = ReplyToken.mint(claims, opts)

    assert {:error, :cross_tenant} =
             ReplyToken.verify(token, %{caller | tenant_id: "other"}, opts)

    assert {:error, :unauthorized_caller} =
             ReplyToken.verify(token, %{caller | actor_id: "other"}, opts)

    assert {:error, :unauthorized_caller} =
             ReplyToken.verify(token, put_in(caller.runtime_binding.actor_uid, "other"), opts)

    assert {:error, :expired} =
             ReplyToken.verify(token, %{caller | expires_at: DateTime.utc_now()}, opts)

    {:ok, expired} = ReplyToken.mint(%{claims | expiry: System.system_time(:second)}, opts)
    assert {:error, :expired} = ReplyToken.verify(expired, caller, opts)
  end

  test "MESH-9 detects changes to the key ID, nonce, tag and ciphertext", %{
    claims: claims,
    caller: caller,
    opts: opts
  } do
    {:ok, token} = ReplyToken.mint(claims, opts)
    <<size, _::binary>> = bytes = Base.url_decode64!(token, padding: false)

    for offset <- [0, 1, 1 + size, 1 + size + 12, byte_size(bytes) - 1] do
      <<head::binary-size(offset), byte, rest::binary>> = bytes

      changed =
        Base.url_encode64(<<head::binary, Bitwise.bxor(byte, 1), rest::binary>>, padding: false)

      assert {:error, :invalid_token} = ReplyToken.verify(changed, caller, opts)
    end

    for invalid <- [nil, %{}, "", "!!", "abc", token <> "=", binary_part(token, 0, 20)] do
      assert {:error, :invalid_token} = ReplyToken.verify(invalid, caller, opts)
    end
  end

  test "AES and Ed25519 rings rotate independently with a one-key overlap", %{
    keys: keys,
    caller: caller,
    claims: claims,
    opts: opts
  } do
    {kid, key} = Keys.current_key(:reply_token, keys)
    assert byte_size(key) == 32
    assert %{"keys" => []} = Keys.jwks(:reply_token, keys)
    {:ok, token} = ReplyToken.mint(claims, opts)
    assert {:ok, new_kid} = Keys.rotate(:reply_token, keys)
    assert {^new_kid, new_key} = Keys.current_key(:reply_token, keys)
    refute key == new_key
    refute kid == new_kid
    assert {:ok, ^claims} = ReplyToken.verify(token, caller, opts)
    assert {:ok, ^key} = Keys.get_key(:reply_token, kid, keys)
    assert :error = Keys.get_key(:mesh_jwt, kid, keys)
    assert :error = Keys.get_key(:charge_token, kid, keys)
    Keys.rotate(:reply_token, keys)
    assert :error = Keys.get_key(:reply_token, kid, keys)
    assert {:error, :invalid_token} = ReplyToken.verify(token, caller, opts)
  end

  test "JWKS publishes only public Ed25519 keys for the requested purpose", %{keys: keys} do
    for purpose <- [:mesh_jwt, :charge_token] do
      {kid, %JOSE.JWK{} = private} = Keys.current_key(purpose, keys)
      assert {:ok, new_kid} = Keys.rotate(purpose, keys)
      assert {:ok, ^private} = Keys.get_key(purpose, kid, keys)
      assert %{"keys" => [current, previous]} = Keys.jwks(purpose, keys)
      assert current["kid"] == new_kid
      assert previous["kid"] == kid

      for public <- [current, previous] do
        assert %{"kty" => "OKP", "crv" => "Ed25519", "x" => _, "alg" => "EdDSA"} = public
        refute Map.has_key?(public, "d")
      end
    end

    refute Keys.jwks(:mesh_jwt, keys) == Keys.jwks(:charge_token, keys)
  end
end
