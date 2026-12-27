defmodule Mesh.IngressCacheSecurityTest do
  use ExUnit.Case, async: true

  alias Mesh.{Config, OptInSup, Policy, Principal, RouteSync, StreamProxy, Supervisor}
  alias Mesh.Ingress.{CallerCache, ExtAuthz, Hostname}

  @domain "apps.mesh.localhost"
  @route_id "abcdef0123456789abcdef0123456789"
  @other "0123456789abcdef0123456789abcdef"
  @host "a-#{@route_id}.#{@domain}"

  defmodule ControlledRuntime do
    @behaviour Mesh.Runtime

    def start_state(initial) do
      {:ok, pid} = Agent.start_link(fn -> initial end)
      pid
    end

    def update(agent, fun), do: Agent.update(agent, fun)
    def get(agent, fun), do: Agent.get(agent, fun)

    @impl true
    def verify_caller(token, opts) do
      agent = Keyword.fetch!(opts, :agent)

      {observer, response} =
        Agent.get_and_update(agent, fn state ->
          state = Map.update(state, :verify_calls, 1, &(&1 + 1))
          resp = Map.get(state.callers, token, {:error, :unauthorized})
          {{state[:observer], resp}, state}
        end)

      if observer, do: send(observer, {:verify, token})
      response
    end

    @impl true
    def resolve_endpoint(tenant, uid, opts) do
      agent = Keyword.fetch!(opts, :agent)

      {observer, action} =
        Agent.get_and_update(agent, fn state ->
          state = Map.update(state, :resolve_calls, 1, &(&1 + 1))
          {{state[:observer], state.resolve_fn}, state}
        end)

      if observer, do: send(observer, {:resolve, tenant, uid, opts})
      action.(tenant, uid, opts)
    end

    @impl true
    def lookup_route(_, _, _), do: {:error, :not_found}

    @impl true
    def wake(_, _, _, _), do: {:error, :unavailable}
  end

  defp request(headers, extra \\ %{}) do
    Map.merge(
      %{method: "GET", scheme: "https", host: @host, path: "/", headers: headers},
      extra
    )
  end

  defp bearer(token), do: {"x-mesh-authorization", "Bearer " <> token}

  defp make_principal(id, zone, opts \\ []) do
    exp =
      Keyword.get_lazy(opts, :expires_at, fn ->
        DateTime.add(DateTime.utc_now(), 60, :second)
      end)

    {:ok, principal} =
      Principal.from_verified(%{
        tenant_id: Keyword.get(opts, :tenant_id, "t"),
        actor_id: id,
        zone: zone,
        groups: Keyword.get(opts, :groups, ["eng"]),
        expires_at: exp,
        runtime_binding: %{actor_uid: id, activation_id: "caller-act", runtime_ref: "caller"}
      })

    principal
  end

  defp start_mesh(tag, ingress_overrides \\ %{}) do
    ns = Module.concat(__MODULE__, :"Tree_#{tag}_#{System.unique_integer([:positive])}")
    names = Supervisor.names(ns)

    ingress =
      Map.merge(
        %{
          enabled: true,
          local_dev_only: true,
          sandbox_domain: @domain,
          interstitial_enabled: false,
          proxy_port: nil
        },
        ingress_overrides
      )

    {:ok, config} =
      Config.validate(%{
        http: %{enabled: false},
        wedges: %{ingress: ingress}
      })

    sup = start_supervised!({Supervisor, [config: config] ++ names}, id: ns)
    opts = [config: config] ++ names

    assert {:ok, _} =
             Policy.reload(
               %{
                 version: 1,
                 tenants: %{
                   "t" => %{
                     rules: [
                       %{
                         from_zone: "client",
                         to_zone: "reviewer",
                         capabilities: [:discover, :route]
                       }
                     ]
                   }
                 }
               },
               opts
             )

    {sup, opts}
  end

  defp seed_route(opts, overrides \\ %{}) do
    {:ok, hostname} = Hostname.format_host("a", @route_id, @domain)

    base = %{
      route_id: @route_id,
      shard: "a",
      tenant_id: "t",
      hostname: hostname,
      owner_actor_id: "app",
      owner_actor_uid: "app",
      owner_zone: "reviewer",
      activation_id: "act-1",
      runtime_ref: "app/1",
      endpoint_name: "web",
      upstream_url: "http://192.0.2.10:80",
      endpoint_verified_at_ms: System.system_time(:millisecond),
      allow_groups: ["eng"],
      parked: false
    }

    {:ok, route} = RouteSync.put_route(Map.merge(base, overrides), opts)
    route
  end

  describe "config defaults and total revocation bound" do
    test "caching and SWR are disabled by default and OptInSup spawns no CallerCache" do
      default = Config.default()
      assert default.wedges.ingress.caller_cache_ttl_ms == 0
      assert default.wedges.ingress.endpoint_stale_while_revalidate_ms == 0

      {:ok, config} =
        Config.validate(%{
          wedges: %{ingress: %{enabled: true, local_dev_only: true, sandbox_domain: @domain}}
        })

      {:ok, {_, children}} = OptInSup.init(config: config)
      ids = Enum.map(children, & &1.id)
      refute CallerCache in ids

      {:ok, cached_config} =
        Config.validate(%{
          wedges: %{
            ingress: %{
              enabled: true,
              local_dev_only: true,
              sandbox_domain: @domain,
              caller_cache_ttl_ms: 5_000,
              endpoint_stale_while_revalidate_ms: 20_000
            }
          }
        })

      {:ok, {_, cached_children}} = OptInSup.init(config: cached_config)
      assert CallerCache in Enum.map(cached_children, & &1.id)
    end

    test "config validation enforces total revocation bounds for caller cache and SWR" do
      validate = fn ingress ->
        Config.validate(%{
          cluster: %{net_ticktime_ms: 10_000, revocation_bound_ms: 30_000},
          wedges: %{
            ingress:
              Map.merge(
                %{enabled: true, local_dev_only: true, sandbox_domain: @domain, lease_ttl_ms: 20_000},
                ingress
              )
          }
        })
      end

      # Valid bounds: 5_000 + 20_000 < 30_000 and 5_000 + 20_000 + 1_000 <= 30_000.
      assert {:ok, _} =
               validate.(%{
                 caller_cache_ttl_ms: 5_000,
                 endpoint_ttl_ms: 5_000,
                 endpoint_stale_while_revalidate_ms: 20_000
               })

      # Negative values rejected.
      assert {:error, [_ | _]} = validate.(%{caller_cache_ttl_ms: -1})
      assert {:error, [_ | _]} = validate.(%{endpoint_stale_while_revalidate_ms: -1})

      # caller_cache_ttl_ms + lease_ttl_ms must stay strictly below revocation_bound_ms.
      assert {:error, errors} = validate.(%{caller_cache_ttl_ms: 10_000})
      assert Enum.any?(errors, &String.contains?(&1, "caller_cache_ttl_ms"))
      assert {:ok, _} = validate.(%{caller_cache_ttl_ms: 9_999})

      # SWR requires positive endpoint_ttl_ms so endpoint_ttl_ms: 0 always stays synchronous.
      assert {:error, errors} =
               validate.(%{endpoint_ttl_ms: 0, endpoint_stale_while_revalidate_ms: 5_000})

      assert Enum.any?(errors, &String.contains?(&1, "positive endpoint_ttl_ms"))

      # endpoint_ttl_ms + endpoint_stale_while_revalidate_ms must leave >= 1s for refresh timeout.
      assert {:error, errors} =
               validate.(%{endpoint_ttl_ms: 5_000, endpoint_stale_while_revalidate_ms: 24_001})

      assert Enum.any?(errors, &String.contains?(&1, "revocation_bound_ms"))

      assert {:ok, _} =
               validate.(%{endpoint_ttl_ms: 5_000, endpoint_stale_while_revalidate_ms: 24_000})
    end
  end

  describe "CallerCache scope, expiry, immediate denies, and fail-closed defaults" do
    test "default off calls VerifyCaller every time and never reads ETS" do
      {_sup, opts} = start_mesh(:default_off)
      seed_route(opts)
      viewer = make_principal("viewer", "client")

      agent =
        ControlledRuntime.start_state(%{
          observer: self(),
          callers: %{"secret-tok" => {:ok, viewer}},
          resolve_fn: fn _, _, _ -> {:error, :not_found} end
        })

      call_opts = [runtime: {ControlledRuntime, [agent: agent]}] ++ opts
      assert {:allow, _} = ExtAuthz.check(request([bearer("secret-tok")]), call_opts)
      assert {:allow, _} = ExtAuthz.check(request([bearer("secret-tok")]), call_opts)
      assert ControlledRuntime.get(agent, & &1.verify_calls) == 2
    end

    test "hashes credentials, isolates adapter scopes, and never caches negative results" do
      {_sup, opts} = start_mesh(:scope, %{caller_cache_ttl_ms: 5_000})
      seed_route(opts)
      p1 = make_principal("viewer-1", "client")
      p2 = make_principal("viewer-2", "client")

      agent1 =
        ControlledRuntime.start_state(%{
          callers: %{"shared-token" => {:ok, p1}},
          resolve_fn: fn _, _, _ -> {:error, :not_found} end
        })

      agent2 =
        ControlledRuntime.start_state(%{
          callers: %{"shared-token" => {:ok, p2}, "bad" => {:error, :unauthorized}},
          resolve_fn: fn _, _, _ -> {:error, :not_found} end
        })

      opts1 = [runtime: {ControlledRuntime, [agent: agent1]}] ++ opts
      opts2 = [runtime: {ControlledRuntime, [agent: agent2]}] ++ opts

      assert {:allow, %{principal: ^p1}} = ExtAuthz.check(request([bearer("shared-token")]), opts1)
      assert {:allow, %{principal: ^p1}} = ExtAuthz.check(request([bearer("shared-token")]), opts1)
      assert ControlledRuntime.get(agent1, & &1.verify_calls) == 1

      # Same token string against a different adapter scope must not hit agent1's entry.
      assert {:allow, %{principal: ^p2}} = ExtAuthz.check(request([bearer("shared-token")]), opts2)
      assert ControlledRuntime.get(agent2, & &1.verify_calls) == 1

      # Raw token must never appear in the ETS table.
      entries = :ets.tab2list(opts[:caller_cache])
      refute Enum.any?(entries, &String.contains?(inspect(&1), "shared-token"))

      # Negative results are never cached: unauthenticated calls always hit runtime and stay identical.
      assert {:deny, %{status: 401}} = d1 = ExtAuthz.check(request([bearer("bad")]), opts2)

      assert d1 ==
               ExtAuthz.check(
                 request([bearer("bad")], %{host: "a-#{@other}.#{@domain}"}),
                 opts2
               )

      assert ControlledRuntime.get(agent2, & &1.verify_calls) == 3

      # Stopping CallerCache falls back to live VerifyCaller rather than failing open.
      GenServer.stop(opts[:caller_cache])
      assert {:allow, %{principal: ^p1}} = ExtAuthz.check(request([bearer("shared-token")]), opts1)
      assert ControlledRuntime.get(agent1, & &1.verify_calls) == 2
    end

    test "respects cache TTL and principal expires_at, and enforces immediate denies" do
      {_sup, opts} = start_mesh(:expiry_deny, %{caller_cache_ttl_ms: 5_000})
      seed_route(opts)

      short_lived =
        make_principal("ephemeral", "client",
          expires_at: DateTime.add(DateTime.utc_now(), 80, :millisecond)
        )

      long_lived = make_principal("viewer", "client")

      agent =
        ControlledRuntime.start_state(%{
          callers: %{
            "short" => {:ok, short_lived},
            "long" => {:ok, long_lived}
          },
          resolve_fn: fn _, _, _ -> {:error, :not_found} end
        })

      call_opts = [runtime: {ControlledRuntime, [agent: agent]}] ++ opts

      # Principal expires_at caps the cache even when caller_cache_ttl_ms is 5_000 ms.
      assert {:allow, _} = ExtAuthz.check(request([bearer("short")]), call_opts)
      assert ControlledRuntime.get(agent, & &1.verify_calls) == 1
      Process.sleep(110)
      assert {:deny, %{status: 401}} = ExtAuthz.check(request([bearer("short")]), call_opts)
      assert ControlledRuntime.get(agent, & &1.verify_calls) == 2

      # Short explicit TTL expires and re-verifies against runtime.
      short_ttl_opts = Keyword.put(call_opts, :caller_cache_ttl_ms, 50)
      assert {:allow, _} = ExtAuthz.check(request([bearer("long")]), short_ttl_opts)
      ControlledRuntime.update(agent, &put_in(&1.callers["long"], {:error, :unauthorized}))
      Process.sleep(70)
      assert {:deny, %{status: 401}} = ExtAuthz.check(request([bearer("long")]), short_ttl_opts)

      # Re-populate cache with 5s TTL and verify immediate denies on RouteSync + Policy.
      ControlledRuntime.update(agent, &put_in(&1.callers["long"], {:ok, long_lived}))
      assert {:allow, _} = ExtAuthz.check(request([bearer("long")]), call_opts)

      # Policy removal denies immediately while caller is cached.
      assert {:ok, _} = Policy.reload(%{version: 2, tenants: %{"t" => %{rules: []}}}, opts)
      assert {:deny, %{status: 404}} = ExtAuthz.check(request([bearer("long")]), call_opts)

      assert {:ok, _} =
               Policy.reload(
                 %{
                   version: 3,
                   tenants: %{
                     "t" => %{
                       rules: [
                         %{
                           from_zone: "client",
                           to_zone: "reviewer",
                           capabilities: [:discover, :route]
                         }
                       ]
                     }
                   }
                 },
                 opts
               )

      assert {:allow, _} = ExtAuthz.check(request([bearer("long")]), call_opts)

      # RouteSync.revoke_principal denies immediately while caller is cached.
      {:ok, _} = RouteSync.revoke_principal("t", Principal.actor_uid(long_lived), opts)
      assert {:deny, %{status: 404}} = ExtAuthz.check(request([bearer("long")]), call_opts)
    end
  end

  describe "SWR endpoint refresh: MESH-7, epoch changes, refresh failure, and bounds" do
    test "serves stale within SWR window, coalesces async refresh, enforces MESH-7 and hard expiry" do
      {_sup, opts} =
        start_mesh(:swr_basic, %{
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        })

      viewer = make_principal("viewer", "client")
      outsider = make_principal("outsider", "client", groups: [])
      now_ms = System.system_time(:millisecond)

      # Age = 100ms -> inside SWR window [50, 550).
      seed_route(opts, %{endpoint_verified_at_ms: now_ms - 100})

      gate = self()

      agent =
        ControlledRuntime.start_state(%{
          observer: self(),
          callers: %{"viewer" => {:ok, viewer}, "outsider" => {:ok, outsider}},
          resolve_fn: fn "t", "app", r_opts ->
            send(gate, {:resolve_started, self(), r_opts[:timeout]})

            receive do
              :release ->
                {:ok,
                 %{
                   runtime_binding: %{
                     actor_uid: "app",
                     activation_id: "act-1",
                     runtime_ref: "app/1"
                   },
                   upstream_uri: "http://192.0.2.10:80",
                   parked: false
                 }}
            end
          end
        })

      call_opts =
        [
          runtime: {ControlledRuntime, [agent: agent]},
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        ] ++ opts

      # MESH-7: unauthenticated and unauthorized callers never trigger background SWR refresh.
      assert {:deny, %{status: 401}} = ExtAuthz.check(request([bearer("unknown")]), call_opts)
      assert {:deny, %{status: 403}} = ExtAuthz.check(request([bearer("outsider")]), call_opts)
      refute_receive {:resolve_started, _, _}, 50

      # Authorized caller gets immediate allow and triggers exactly one coalesced refresh.
      assert {:allow, %{route: %{route_epoch: 1}}} =
               ExtAuthz.check(request([bearer("viewer")]), call_opts)

      assert {:allow, %{route: %{route_epoch: 1}}} =
               ExtAuthz.check(request([bearer("viewer")]), call_opts)

      assert_receive {:resolve_started, worker, timeout}, 500
      refute_receive {:resolve_started, _, _}, 50
      # Timeout must stay bounded below revocation_bound_ms - (ttl + swr).
      assert timeout <= 5_000
      assert 50 + 500 + timeout <= 30_000

      send(worker, :release)

      wait_until(fn ->
        {:ok, r} = RouteSync.lookup_route(@route_id, opts)
        r.endpoint_verified_at_ms > now_ms - 100
      end)

      # Hard expiry (age >= ttl + swr) must NOT serve stale; must resolve synchronously.
      stale_past_bound = now_ms - 1_000

      {:ok, _} =
        RouteSync.put_route(
          %{
            route_id: @route_id,
            shard: "a",
            tenant_id: "t",
            hostname: @host,
            owner_actor_id: "app",
            owner_actor_uid: "app",
            owner_zone: "reviewer",
            activation_id: "act-1",
            runtime_ref: "app/1",
            endpoint_name: "web",
            upstream_url: "http://192.0.2.10:80",
            endpoint_verified_at_ms: stale_past_bound,
            allow_groups: ["eng"],
            route_epoch: 2,
            parked: false
          },
          opts
        )

      ControlledRuntime.update(agent, fn s ->
        %{
          s
          | resolve_fn: fn _, _, _ ->
              {:ok,
               %{
                 runtime_binding: %{
                   actor_uid: "app",
                   activation_id: "act-2",
                   runtime_ref: "app/2"
                 },
                 upstream_uri: "http://192.0.2.20:80",
                 parked: false
               }}
            end
        }
      end)

      assert {:allow, %{route: %{activation_id: "act-2", route_epoch: 3}}} =
               ExtAuthz.check(request([bearer("viewer")]), call_opts)
    end

    test "refresh failure and worker crash invalidate the route fail-closed and notify subscribers" do
      {_sup, opts} =
        start_mesh(:swr_fail, %{
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        })

      :ok = RouteSync.subscribe(self(), opts)
      viewer = make_principal("viewer", "client")
      now_ms = System.system_time(:millisecond)
      seed_route(opts, %{endpoint_verified_at_ms: now_ms - 100})

      agent =
        ControlledRuntime.start_state(%{
          callers: %{"viewer" => {:ok, viewer}},
          resolve_fn: fn _, _, _ -> {:error, :unavailable} end
        })

      call_opts =
        [
          runtime: {ControlledRuntime, [agent: agent]},
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        ] ++ opts

      assert {:allow, _} = ExtAuthz.check(request([bearer("viewer")]), call_opts)

      assert_receive {:mesh_route_changed, @route_id}, 500

      assert {:ok, %{upstream_url: nil, endpoint_verified_at_ms: 0, route_epoch: 2}} =
               RouteSync.lookup_route(@route_id, opts)

      # Subsequent request must fail closed synchronously (invalidated route is never SWR-eligible).
      assert {:deny, %{status: 404}} = ExtAuthz.check(request([bearer("viewer")]), call_opts)

      # Restore route at epoch 3 and test abnormal worker exit (crash).
      assert {:ok, _} =
               RouteSync.put_route(
                 %{
                   route_id: @route_id,
                   shard: "a",
                   tenant_id: "t",
                   hostname: @host,
                   owner_actor_id: "app",
                   owner_actor_uid: "app",
                   owner_zone: "reviewer",
                   activation_id: "act-1",
                   runtime_ref: "app/1",
                   endpoint_name: "web",
                   upstream_url: "http://192.0.2.10:80",
                   endpoint_verified_at_ms: now_ms - 100,
                   allow_groups: ["eng"],
                   route_epoch: 3,
                   parked: false
                 },
                 opts
               )

      assert_receive {:mesh_route_changed, @route_id}, 500

      ControlledRuntime.update(agent, fn s ->
        %{s | resolve_fn: fn _, _, _ -> Process.exit(self(), :kill) end}
      end)

      assert {:allow, _} = ExtAuthz.check(request([bearer("viewer")]), call_opts)
      assert_receive {:mesh_route_changed, @route_id}, 500

      assert {:ok, %{upstream_url: nil, endpoint_verified_at_ms: 0, route_epoch: 4}} =
               RouteSync.lookup_route(@route_id, opts)
    end

    test "in-flight refresh respects concurrent epoch advance and revocation" do
      {_sup, opts} =
        start_mesh(:swr_epoch, %{
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        })

      viewer = make_principal("viewer", "client")
      now_ms = System.system_time(:millisecond)
      route = seed_route(opts, %{endpoint_verified_at_ms: now_ms - 100})
      parent = self()

      agent =
        ControlledRuntime.start_state(%{
          callers: %{"viewer" => {:ok, viewer}},
          resolve_fn: fn _, _, _ ->
            send(parent, {:in_flight, self()})

            receive do
              {:finish, result} -> result
            end
          end
        })

      call_opts =
        [
          runtime: {ControlledRuntime, [agent: agent]},
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        ] ++ opts

      assert {:allow, _} = ExtAuthz.check(request([bearer("viewer")]), call_opts)
      assert_receive {:in_flight, worker}, 500

      # Advance route to epoch 2 while epoch-1 refresh is in flight.
      {:ok, newer} =
        RouteSync.put_route(
          %{
            route
            | route_epoch: 2,
              activation_id: "act-2",
              upstream_url: "http://192.0.2.99:80",
              endpoint_verified_at_ms: System.system_time(:millisecond)
          },
          opts
        )

      # Stale failure from epoch 1 must NOT invalidate epoch 2.
      send(worker, {:finish, {:error, :not_found}})
      Process.sleep(50)
      assert {:ok, ^newer} = RouteSync.lookup_route(@route_id, opts)

      # Now test revocation while refresh is in flight: refresh success must NOT resurrect route.
      {:ok, stale2} =
        RouteSync.put_route(
          %{newer | route_epoch: 3, endpoint_verified_at_ms: now_ms - 100},
          opts
        )

      assert {:allow, _} = ExtAuthz.check(request([bearer("viewer")]), call_opts)
      assert_receive {:in_flight, worker2}, 500

      {:ok, _} = RouteSync.revoke_route("t", stale2.route_id, opts)

      send(
        worker2,
        {:finish,
         {:ok,
          %{
            runtime_binding: %{actor_uid: "app", activation_id: "act-2", runtime_ref: "app/1"},
            upstream_uri: "http://192.0.2.99:80",
            parked: false
          }}}
      )

      Process.sleep(50)
      assert {:error, :revoked} = RouteSync.lookup_route(@route_id, opts)
      assert RouteSync.revoked?("t", @route_id, "viewer", opts)
    end

    test "parked, unverified, and endpoint_ttl_ms: 0 routes never use SWR" do
      {_sup, opts} =
        start_mesh(:swr_guards, %{
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        })

      now_ms = System.system_time(:millisecond)
      route = seed_route(opts, %{endpoint_verified_at_ms: now_ms - 100})

      assert RouteSync.endpoint_stale_revalidatable?(route, opts)
      refute RouteSync.endpoint_stale_revalidatable?(%{route | parked: true}, opts)
      refute RouteSync.endpoint_stale_revalidatable?(%{route | upstream_url: nil}, opts)
      refute RouteSync.endpoint_stale_revalidatable?(%{route | endpoint_verified_at_ms: nil}, opts)
      refute RouteSync.endpoint_stale_revalidatable?(%{route | endpoint_verified_at_ms: 0}, opts)

      # Backward clock jump (verified in the future) fails closed to synchronous lookup.
      refute RouteSync.endpoint_stale_revalidatable?(
               %{route | endpoint_verified_at_ms: now_ms + 5_000},
               opts
             )

      # endpoint_ttl_ms: 0 disables SWR even if SWR option is positive.
      refute RouteSync.endpoint_stale_revalidatable?(route, [endpoint_ttl_ms: 0] ++ opts)
      refute RouteSync.endpoint_stale_revalidatable?(route, [endpoint_stale_while_revalidate_ms: 0] ++ opts)
    end

    test "SWR pre-verifies replicated routes with pinned activation_id and invalidates mismatches" do
      agent =
        ControlledRuntime.start_state(%{
          callers: %{},
          resolve_fn: fn "t", "app", r_opts ->
            case r_opts[:activation_id] do
              "act-good" ->
                {:ok,
                 %{
                   runtime_binding: %{
                     actor_uid: "app",
                     activation_id: "act-good",
                     runtime_ref: "app/good"
                   },
                   upstream_uri: "http://192.0.2.10:80",
                   parked: false
                 }}

              _ ->
                {:error, :not_found}
            end
          end
        })

      {:ok, config} =
        Config.validate(%{
          http: %{enabled: false},
          wedges: %{
            ingress: %{
              enabled: true,
              local_dev_only: true,
              sandbox_domain: @domain,
              endpoint_ttl_ms: 5_000,
              endpoint_stale_while_revalidate_ms: 20_000
            }
          }
        })

      table = Module.concat(__MODULE__, :"Prewarm_#{System.unique_integer([:positive])}")

      rs =
        start_supervised!(
          {RouteSync,
           name: nil,
           route_table: table,
           pg: __MODULE__.NoPG,
           clustered: true,
           sandbox_domain: @domain,
           config: config,
           runtime: {ControlledRuntime, [agent: agent]}}
        )

      rs_opts = [route_sync: rs, route_table: table]

      good = %{
        route_id: @route_id,
        shard: "a",
        tenant_id: "t",
        hostname: @host,
        owner_actor_id: "app",
        owner_actor_uid: "app",
        owner_zone: "reviewer",
        activation_id: "act-good",
        runtime_ref: "app/good",
        endpoint_name: "web",
        upstream_url: "http://192.0.2.10:80",
        route_epoch: 1,
        revocation_version: 0,
        parked: false
      }

      bad_host = "a-#{@other}.#{@domain}"
      bad = %{good | route_id: @other, hostname: bad_host, activation_id: "act-stale"}

      :ok = RouteSync.merge_remote_snapshot("remote-owner", 1, [good, bad], [], rs_opts)

      wait_until(fn ->
        with {:ok, g} <- RouteSync.lookup_route(@route_id, rs_opts),
             {:ok, b} <- RouteSync.lookup_route(@other, rs_opts) do
          is_integer(g.endpoint_verified_at_ms) and g.endpoint_verified_at_ms > 0 and
            b.upstream_url == nil and b.endpoint_verified_at_ms == 0
        else
          _ -> false
        end
      end)
    end

    test "StreamProxy.take_grant respects SWR without duplicate sync ResolveEndpoint and fails closed when off" do
      {_sup, opts} =
        start_mesh(:swr_proxy_grant, %{
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        })

      viewer = make_principal("viewer", "client")
      now_ms = System.system_time(:millisecond)
      seed_route(opts, %{endpoint_verified_at_ms: now_ms - 100})
      gate = self()

      agent =
        ControlledRuntime.start_state(%{
          callers: %{"viewer" => {:ok, viewer}},
          resolve_fn: fn _, _, _ ->
            send(gate, {:proxy_resolve, self()})

            receive do
              {:reply, res} -> res
            end
          end
        })

      call_opts =
        [
          runtime: {ControlledRuntime, [agent: agent]},
          endpoint_ttl_ms: 50,
          endpoint_stale_while_revalidate_ms: 500
        ] ++ opts

      req = request([bearer("viewer")])
      assert {:allow, decision} = ExtAuthz.check(req, call_opts)
      assert :ok = StreamProxy.grant(req, decision, call_opts)
      assert_receive {:proxy_resolve, worker}, 500

      conn =
        Plug.Test.conn(:get, "/")
        |> Map.put(:host, @host)
        |> Map.put(:req_headers, decision.set_headers ++ [{"host", @host}])

      # Must take the grant immediately via SWR without spawning a second synchronous ResolveEndpoint.
      assert {:ok, %{route: %{route_id: @route_id}}} = StreamProxy.take_grant(conn, call_opts)
      refute_receive {:proxy_resolve, _}, 50

      # With SWR disabled (or endpoint_ttl_ms: 0), take_grant must resolve synchronously and fail closed on error.
      assert :ok = StreamProxy.grant(req, decision, call_opts)

      ControlledRuntime.update(agent, fn s ->
        %{s | resolve_fn: fn _, _, _ -> {:error, :not_found} end}
      end)

      assert :error =
               StreamProxy.take_grant(
                 conn,
                 Keyword.put(call_opts, :endpoint_stale_while_revalidate_ms, 0)
               )

      send(worker, {:reply, {:error, :not_found}})
    end
  end

  defp wait_until(fun, attempts \\ 50)
  defp wait_until(fun, 0), do: assert(fun.())

  defp wait_until(fun, attempts) do
    if fun.() do
      :ok
    else
      Process.sleep(20)
      wait_until(fun, attempts - 1)
    end
  end
end
