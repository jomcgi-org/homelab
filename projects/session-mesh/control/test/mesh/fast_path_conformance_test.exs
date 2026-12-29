defmodule Mesh.Ingress.FastPathConformanceTest do
  @moduledoc """
  `Mesh.Ingress.ExtAuthz` and the warm path of `libmesh_envoy.so` must give one
  answer. This runs the Elixir side of `fast_path_conformance.json`, and
  `envoy-module/src/conformance_test.rs` runs the Rust side. The last test proves
  that `EnvoyControl` sends the facts that the Rust side starts from.
  """
  use ExUnit.Case
  import Mesh.EnvoyModuleFake, only: [connect: 1, dir: 0, next: 1]
  alias Mesh.{Adapter.Stub, Config, Principal, RouteSync}
  alias Mesh.Ingress.{ExtAuthz, Headers}

  @fixture Path.join(__DIR__, "../support/fast_path_conformance.json")
  @external_resource @fixture
  @random ["x-mesh-charge-handle", "traceparent"]

  setup context do
    doc = @fixture |> File.read!() |> Jason.decode!()
    settings = doc["config"]
    path = Path.join(dir(), "control.sock")

    ingress = %{
      enabled: true,
      auth_host: settings["auth_host"],
      sandbox_domain: settings["sandbox_domain"],
      launch_zones: ["client"],
      # The table holds each kind of route. A request sets its own options.
      route_id_format: :words,
      named_routes: %{enabled: true},
      caller_cache_ttl_ms: settings["caller_cache_ttl_ms"],
      endpoint_ttl_ms: doc["endpoint_ttl_ms"],
      endpoint_stale_while_revalidate_ms: settings["endpoint_swr_ms"],
      envoy_module: %{enabled: true, control_socket: path}
    }

    {:ok, config} = Config.validate(%{wedges: %{ingress: ingress}, http: %{enabled: false}})
    seed = Base.decode64!(doc["session_key"]["seed_b64"])

    opts =
      Mesh.Supervisor.names(Module.concat(__MODULE__, "T#{:erlang.phash2(context.test)}")) ++
        [
          config: config,
          initial_policy: policy(doc["policy"]),
          rate_limit: 100_000,
          pseudonym_key: Base.decode64!(settings["pseudonym_key_b64"]),
          mesh_jwt_keys: [{doc["session_key"]["kid"], seed}],
          sandbox_domain: settings["sandbox_domain"],
          shard: settings["shard"]
        ]

    start_supervised!({Mesh.Supervisor, opts})

    for {token, %{"principal" => name}} <- doc["callers"],
        do: Stub.put_token(opts[:stub], token, principal(doc["principals"][name]))

    started = System.system_time(:millisecond)
    for {_, route} <- doc["routes"], do: put(route, started, opts)

    for stone <- doc["tombstones"] do
      {:ok, _} =
        case stone do
          %{"kind" => "route"} -> RouteSync.revoke_route(stone["tenant_id"], stone["route_id"], opts)
          %{"kind" => "principal"} -> RouteSync.revoke_principal(stone["tenant_id"], stone["actor_uid"], opts)
          %{"kind" => "tenant"} -> RouteSync.kill_tenant(stone["tenant_id"], opts)
        end
    end

    %{doc: doc, opts: opts, path: path, started: started}
  end

  defp policy(%{"version" => version, "tenants" => tenants}) do
    tenants =
      Map.new(tenants, fn {tenant, %{"edges" => edges}} ->
        rules =
          for [from, to, capabilities] <- edges,
              do: %{from_zone: from, to_zone: to, capabilities: Enum.map(capabilities, &String.to_existing_atom/1)}

        {tenant, %{admin_zones: ["admin"], rules: rules}}
      end)

    %{version: version, tenants: tenants}
  end

  defp principal(fields) do
    {:ok, principal} =
      Principal.from_verified(%{
        tenant_id: fields["tenant_id"],
        zone: fields["zone"],
        actor_id: fields["actor_id"],
        groups: fields["groups"],
        expires_at: System.system_time(:second) + 600,
        runtime_binding: %{actor_uid: fields["actor_uid"], activation_id: "first", runtime_ref: "local"}
      })

    principal
  end

  @same ~w(route_id shard tenant_id owner_actor_uid owner_zone route_epoch activation_id runtime_ref parked
           allow_iframe_embed interstitial_enabled allow_principals allow_zones allow_groups)

  defp put(route, now, opts) do
    age = route["endpoint_age_ms"]

    grant =
      Map.new(@same, &{String.to_existing_atom(&1), route[&1]})
      |> Map.merge(%{
        owner_actor_id: "app",
        upstream_url: "http://" <> route["upstream_addr"],
        frame_ancestors: route["frame_ancestors"] || [],
        endpoint_verified_at_ms: age && now - age
      })

    {:ok, stored} =
      case route["owner_binding"] do
        nil ->
          RouteSync.put_route(grant, opts)

        [_, _, 0] ->
          RouteSync.put_named_route(grant, opts)

        [_, _, 1] ->
          first = Map.merge(grant, %{owner_actor_uid: "uid-old", route_epoch: 1})
          {:ok, _} = RouteSync.put_named_route(first, opts)
          RouteSync.rebind_named_route(grant, opts)
      end

    assert stored.hostname == route["hostname"]
    assert RouteSync.binding_id(stored) == route["binding_id"]
  end

  # The same token as `cookie` of conformance_test.rs.
  defp cookie(doc, cookie, now_ms) do
    who = doc["principals"][cookie["principal"]]
    header = %{"alg" => "EdDSA", "typ" => "mesh-session+jwt", "kid" => doc["session_key"]["kid"]}

    claims = %{
      "iss" => doc["config"]["mesh_issuer"],
      "exp" => div(now_ms, 1000) + (cookie["exp_in_s"] || 600),
      "route_id" => doc["routes"][cookie["route"]]["route_id"],
      "embed" => false,
      "tenant_id" => who["tenant_id"],
      "actor_id" => who["actor_id"],
      "zone" => who["zone"],
      "groups" => who["groups"],
      "runtime_binding" => %{"actor_uid" => who["actor_uid"], "activation_id" => "first", "runtime_ref" => "local"}
    }

    signed =
      [Map.merge(header, cookie["header"] || %{}), Map.merge(claims, cookie["claims"] || %{})]
      |> Enum.map_join(".", &Base.url_encode64(Jason.encode!(&1), padding: false))

    <<first, rest::binary>> = seed = Base.decode64!(doc["session_key"]["seed_b64"])
    seed = if cookie["seed"] == "other", do: <<Bitwise.bxor(first, 1), rest::binary>>, else: seed
    signature = :crypto.sign(:eddsa, :none, signed, [seed, :ed25519])
    signed <> "." <> Base.url_encode64(signature, padding: false)
  end

  defp config(config, settings) do
    update_in(config.wedges.ingress, fn ingress ->
      %{
        ingress
        | route_id_format: String.to_existing_atom(settings["route_id_format"]),
          named_routes: %{ingress.named_routes | enabled: settings["named_routes_enabled"]},
          interstitial_enabled: settings["interstitial_enabled"],
          caller_cache_ttl_ms: settings["caller_cache_ttl_ms"],
          local_dev_only: settings["local_dev_only"]
      }
    end)
  end

  defp check(ctx, item, cookies) do
    settings = Map.merge(ctx.doc["config"], item["config"] || %{})
    scheme = if settings["local_dev_only"], do: :http, else: :https

    headers =
      for [name, value] <- item["headers"],
          do: {name, Enum.reduce(cookies, value, fn {key, token}, text -> String.replace(text, "{#{key}}", token) end)}

    request = %{
      method: item["method"] || "GET",
      path: (item["path"] || "/") |> String.split("?") |> hd(),
      host: item["host"] || ctx.doc["routes"][item["route"]]["hostname"],
      port: item["port"] || %{http: 80, https: 443}[scheme],
      scheme: scheme,
      headers: headers,
      remote_ip: {127, 0, 0, 1}
    }

    opts =
      Keyword.merge(ctx.opts,
        config: config(ctx.opts[:config], settings),
        wake_fn: fn -> {:error, :unavailable} end
      )

    ExtAuthz.check(request, opts)
  end

  # What the fixture says about this answer.
  defp seen({:allow, decision}, _) do
    {random, headers} = Enum.split_with(decision.forwarded_headers, fn {name, _} -> name in @random end)
    assert [handle] = for({"x-mesh-charge-handle", value} <- random, do: value)
    assert [trace] = for({"traceparent", value} <- random, do: value)
    assert byte_size(handle) == 32 and byte_size(trace) == 55
    %{"status" => 200, "upstream" => headers |> Enum.map(&Tuple.to_list/1) |> Enum.sort()}
  end

  defp seen({:deny, denial}, "deny"),
    do: %{"status" => denial.status, "body" => denial.body, "headers" => denial.headers}

  defp seen({:deny, denial}, _), do: %{"status" => denial.status}

  test "ExtAuthz gives the answers of the fixture", ctx do
    cookies = for {name, fields} <- ctx.doc["cookies"], do: {name, cookie(ctx.doc, fields, ctx.started)}
    cases = ctx.doc["cases"]

    wrong =
      for item <- cases,
          answer = check(ctx, item, cookies),
          got = seen(answer, item["warm"]),
          want = Map.take(item, ["status", "upstream", "body"]),
          # The module sends this header with each denial of its own.
          want = if(item["warm"] == "deny", do: Map.put(want, "headers", [{"x-robots-tag", "noindex"}]), else: want),
          got != want,
          do: "#{item["name"]}: want #{inspect(want)}, got #{inspect(got)}"

    assert wrong == [], Enum.join(wrong, "\n")

    # The module may only answer itself where this gives that answer.
    for %{"warm" => warm, "status" => status, "name" => name} <- cases do
      assert warm == "fallback" or (warm == "allow") == (status == 200), name
    end

    IO.puts("fast path conformance: #{length(cases)} requests, #{inspect(Enum.frequencies_by(cases, & &1["warm"]))}")
    assert length(cases) > 100
  end

  test "a sandbox sets the cookies of the fixture and no others", ctx do
    for [value, kept] <- ctx.doc["set_cookies"] do
      headers = Headers.sanitize_response([{"set-cookie", value}])
      assert Headers.values(headers, "set-cookie") == if(kept, do: [value], else: []), inspect(value)
    end
  end

  test "a content security policy is that of the route", ctx do
    cookies = [{"embed", cookie(ctx.doc, ctx.doc["cookies"]["embed"], ctx.started)}]
    item = Enum.find(ctx.doc["cases"], &(&1["name"] == "a frame with an embed session"))
    assert {:allow, %{response_headers: headers}} = check(ctx, item, cookies)
    assert {"content-security-policy", ctx.doc["routes"]["embed"]["csp"]} in headers
  end

  defp facts(fake, messages \\ []) do
    case next(fake) do
      %{"type" => "lease"} -> Enum.reverse(messages)
      message -> facts(fake, [message | messages])
    end
  end

  test "the control plane sends the facts of the Rust side", ctx do
    fake = connect(ctx.path)

    assert [key, config, jwks, policy | rest] = facts(fake)
    assert %{"type" => "grant_key"} = key
    words = %{"type" => "fast_path_config", "route_id_format" => "words", "named_routes_enabled" => true}
    secret = "caller_cache_key_b64"
    assert Map.delete(config, secret) == ctx.doc["config"] |> Map.merge(words) |> Map.delete(secret)
    {public, _} = :crypto.generate_key(:eddsa, :ed25519, Base.decode64!(ctx.doc["session_key"]["seed_b64"]))
    kid = ctx.doc["session_key"]["kid"]
    assert jwks == %{"type" => "jwks", "keys" => [%{"kid" => kid, "public_b64" => Base.encode64(public)}]}

    sorted = fn policy ->
      update_in(policy["tenants"], &Map.new(&1, fn {id, %{"edges" => edges}} -> {id, Enum.sort(edges)} end))
    end

    assert sorted.(policy) == sorted.(ctx.doc["policy"])

    {stones, [%{"type" => "route_snapshot", "routes" => routes}]} = Enum.split_while(rest, &(&1["type"] == "tombstone"))
    plain = Enum.map(stones, &Map.drop(&1, ["reason", "started_ms", "expires_at_ms"]))
    assert Enum.sort(plain) == Enum.sort(ctx.doc["tombstones"])
    now = System.system_time(:millisecond)
    assert Enum.all?(stones, &(&1["started_ms"] in ctx.started..now and &1["expires_at_ms"] > now))

    want = Map.drop(ctx.doc["routes"], ["denied", "dead"])
    assert length(routes) == map_size(want)
    ttl = ctx.doc["endpoint_ttl_ms"]

    for {name, route} <- want do
      sent = Enum.find(routes, &(&1["route_id"] == route["route_id"]))
      {expiry, sent} = Map.pop(sent, "endpoint_expires_at_ms", :missing)
      assert sent == Map.drop(route, ["endpoint_age_ms", "frame_ancestors"]), name
      assert expiry == if(age = route["endpoint_age_ms"], do: ctx.started - age + ttl)
    end

    # A verified token follows as its digest.
    assert %{"type" => "lookup_handle"} = next(fake)
    item = Enum.find(ctx.doc["cases"], &(&1["name"] == "a group of the audience"))
    assert {:allow, _} = check(ctx, item, [])
    assert %{"type" => "caller_cache_put", "principal" => principal} = caller = next(fake)
    digest = :crypto.mac(:hmac, :sha256, Base.decode64!(config[secret]), "alice-token")
    assert caller["token_hmac_b64"] == Base.encode64(digest)
    left = caller["cache_expires_at_ms"] - System.system_time(:millisecond)
    assert left in 0..config["caller_cache_ttl_ms"]
    alice = ctx.doc["principals"]["alice"]
    assert Map.take(principal, Map.keys(alice)) == alice
    assert principal["expires_at_ms"] > ctx.started
    refute inspect(caller) =~ "alice-token"
  end
end
