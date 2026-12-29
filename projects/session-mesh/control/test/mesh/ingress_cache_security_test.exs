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
          endpoint_stale_while_revalidate_ms: 5_000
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
          endpoint_stale_while_revalidate_ms: 5_000
        ] ++ opts

      assert {:allow, _} = ExtAuthz.check(request([bearer("viewer")]), call_opts)
      assert_receive {:in_flight, worker}, 1_000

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
          %{newer | route_epoch: 3, endpoint_verified_at_ms: System.system_time(:millisecond) - 100},
          opts
        )

      assert {:allow, _} = ExtAuthz.check(request([bearer("viewer")]), call_opts)
      assert_receive {:in_flight, worker2}, 1_000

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

  describe "endpoint checks of a peer" do
    @incremental {RouteSync, :incremental}
    @endpoint_freshness {RouteSync, :endpoint_freshness}

    setup do
      pg = Module.concat(__MODULE__, :"PG_#{System.unique_integer([:positive])}")
      start_supervised!(%{id: pg, start: {:pg, :start_link, [pg]}})

      agent =
        ControlledRuntime.start_state(%{
          callers: %{},
          resolve_fn: fn _, _, _ -> resolved_endpoint() end
        })

      %{pg: pg, agent: agent}
    end

    defp resolved_endpoint do
      {:ok,
       %{
         runtime_binding: %{actor_uid: "app", activation_id: "act-1", runtime_ref: "app/1"},
         upstream_uri: "http://192.0.2.10:80",
         parked: false
       }}
    end

    defp start_replica(ctx, incarnation, extra \\ []) do
      table = Module.concat(__MODULE__, :"Peer_#{System.unique_integer([:positive])}")

      opts =
        Keyword.merge(
          [
            name: nil,
            route_table: table,
            pg: ctx.pg,
            node_incarnation: incarnation,
            sandbox_domain: @domain,
            # The next pull comes after a quarter of this time.
            lease_ttl_ms: 400,
            endpoint_ttl_ms: 5_000,
            endpoint_stale_while_revalidate_ms: 20_000,
            runtime: {ControlledRuntime, [agent: ctx.agent]}
          ],
          extra
        )

      sync = start_supervised!({RouteSync, opts}, id: table)
      [route_sync: sync] ++ Keyword.drop(opts, [:name])
    end

    defp aged(ms), do: %{endpoint_verified_at_ms: System.system_time(:millisecond) - ms}

    defp verified_at(opts) do
      {:ok, route} = RouteSync.lookup_route(@route_id, opts)
      route.endpoint_verified_at_ms
    end

    defp hint(route, age, change \\ %{}) do
      route = Map.merge(route, change)

      {:endpoint_verified, route.route_id, route.route_epoch, route.activation_id, route.runtime_ref,
       route.upstream_url, age}
    end

    defp members(opts), do: :sys.get_state(opts[:route_sync]).peers
    defp freshness_peers(opts), do: :sys.get_state(opts[:route_sync]).freshness_peers

    defp join_as_peer(ctx, opts, pid \\ self()) do
      :ok = :pg.join(ctx.pg, {RouteSync, :owners}, pid)
      wait_until(fn -> is_map_key(members(opts), pid) end)
    end

    defp advertise(opts, known, pid \\ self()),
      do: send(opts[:route_sync], {:pull, pid, known, make_ref()})

    # A route of the test is past its TTL, so this makes a real check.
    defp check(route, opts), do: assert({:ok, _} = RouteSync.ensure_endpoint(route, opts))

    defp forwarder(parent) do
      spawn(fn -> forward(parent) end)
    end

    defp forward(parent) do
      receive do
        message ->
          send(parent, {:peer, self(), message})
          forward(parent)
      end
    end

    test "only a member that names the capability gets the result", ctx do
      opts = start_replica(ctx, "one")
      route = seed_route(opts, aged(10_000))
      both = %{@incremental => true, @endpoint_freshness => true}

      # A process that is not a member gets nothing.
      advertise(opts, both)
      check(route, opts)
      assert freshness_peers(opts) == MapSet.new()
      refute_receive {:endpoint_verified, _, _, _, _, _, _}, 50

      join_as_peer(ctx, opts)
      sync = opts[:route_sync]
      assert_receive {:pull, ^sync, known, _}, 1_000
      assert known[@endpoint_freshness] == true and known[@incremental] == true

      # The previous release has no clause for the message.
      advertise(opts, %{@incremental => true})
      Process.sleep(5)
      check(route, opts)
      refute_receive {:endpoint_verified, _, _, _, _, _, _}, 50

      capable = forwarder(self())
      join_as_peer(ctx, opts, capable)
      advertise(opts, both, capable)
      assert freshness_peers(opts) == MapSet.new([capable])
      Process.sleep(5)
      check(route, opts)

      assert_receive {:peer, ^capable,
                      {:endpoint_verified, @route_id, 1, "act-1", "app/1", "http://192.0.2.10:80", age}},
                     1_000

      assert age in 0..1_000
      refute_receive {:endpoint_verified, _, _, _, _, _, _}, 50
    end

    test "the age counts from the start of the check, and an older check sends nothing", ctx do
      opts = start_replica(ctx, "one")
      route = seed_route(opts, aged(10_000))
      join_as_peer(ctx, opts)
      advertise(opts, %{@endpoint_freshness => true})

      refresh = fn age ->
        assert {:ok, _} = GenServer.call(opts[:route_sync], {:refresh, route, Map.merge(route, aged(age))})
      end

      refresh.(3_000)
      assert_receive {:endpoint_verified, @route_id, 1, _, _, _, age}, 1_000
      assert age in 3_000..4_000

      # The table keeps the later time, which can be that of a peer.
      refresh.(6_000)
      refute_receive {:endpoint_verified, _, _, _, _, _, _}, 50
    end

    test "a check on one replica gives the other the new time, and it ends there", ctx do
      one = start_replica(ctx, "one")
      two = start_replica(ctx, "two")
      wait_until(fn -> MapSet.size(freshness_peers(one)) == 1 and MapSet.size(freshness_peers(two)) == 1 end)

      route = seed_route(one, aged(10_000))
      # The second replica makes its own first check.
      wait_until(fn ->
        match?({:ok, %{endpoint_verified_at_ms: at}} when is_integer(at), RouteSync.lookup_route(@route_id, two))
      end)

      wait_until(fn -> :sys.get_state(two[:route_sync]).refreshing == %{} end)
      # This process is a peer of the second replica, so it would see an echo.
      :ok = :pg.join(ctx.pg, {RouteSync, :owners}, self())
      wait_until(fn -> is_map_key(members(two), self()) end)
      advertise(two, %{@endpoint_freshness => true})
      assert MapSet.member?(freshness_peers(two), self())

      :ok = RouteSync.watch(self(), two)
      before = verified_at(two)
      calls = ControlledRuntime.get(ctx.agent, & &1.resolve_calls)
      Process.sleep(20)
      check(route, one)

      assert_receive {:mesh_route_verified, @route_id}, 1_000
      assert verified_at(two) > before
      assert verified_at(two) <= System.system_time(:millisecond)
      assert ControlledRuntime.get(ctx.agent, & &1.resolve_calls) == calls + 1
      # The grant is the same, so no stream ends.
      refute_receive {:mesh_route_changed, _}, 50
      refute_receive {:endpoint_verified, _, _, _, _, _, _}, 50
    end

    test "the receiver uses its own clock and never goes back", ctx do
      opts = start_replica(ctx, "one")
      route = seed_route(opts, aged(10_000))
      :ok = RouteSync.watch(self(), opts)

      started = System.system_time(:millisecond)
      send(opts[:route_sync], hint(route, 2_000))
      assert_receive {:mesh_route_verified, @route_id}, 1_000
      at = verified_at(opts)
      assert at in (started - 2_000)..(System.system_time(:millisecond) - 2_000)

      send(opts[:route_sync], hint(route, 9_000))
      assert verified_at_after(opts) == at
      refute_receive {:mesh_route_verified, _}, 50
    end

    # The call puts the read after each message that this process sent.
    defp verified_at_after(opts) do
      :sys.get_state(opts[:route_sync])
      [{_, route}] = :ets.lookup(opts[:route_table], @route_id)
      route.endpoint_verified_at_ms
    end

    defp assert_ignored(opts, messages) do
      before = verified_at_after(opts)

      for message <- messages do
        send(opts[:route_sync], message)
        assert {verified_at_after(opts), message} == {before, message}
      end

      refute_receive {:mesh_route_verified, _}, 50
    end

    test "another grant, a bad age or an unknown route changes nothing", ctx do
      opts = start_replica(ctx, "one")
      route = seed_route(opts, aged(10_000))
      :ok = RouteSync.watch(self(), opts)

      assert_ignored(opts, [
        hint(route, 0, %{route_epoch: 0}),
        hint(route, 0, %{route_epoch: 2}),
        hint(route, 0, %{activation_id: "act-2"}),
        hint(route, 0, %{activation_id: nil}),
        hint(route, 0, %{runtime_ref: "app/2"}),
        hint(route, 0, %{runtime_ref: nil}),
        hint(route, 0, %{upstream_url: "http://192.0.2.20:80"}),
        hint(route, 0, %{upstream_url: nil}),
        hint(route, 0, %{route_id: @other}),
        # A key of the table that is not a route.
        hint(route, 0, %{route_id: :vector}),
        hint(route, 0, %{route_id: {:expired, @route_id}}),
        hint(route, -1),
        hint(route, 25_000),
        hint(route, 1.0),
        hint(route, nil)
      ])

      # The same message with nothing wrong has an effect.
      send(opts[:route_sync], hint(route, 0))
      assert_receive {:mesh_route_verified, @route_id}, 1_000
    end

    test "the age limit is the TTL and the stale window", ctx do
      opts = start_replica(ctx, "one")
      route = seed_route(opts, aged(60_000))
      assert_ignored(opts, [hint(route, 25_000)])
      send(opts[:route_sync], hint(route, 24_999))
      assert verified_at_after(opts) > route.endpoint_verified_at_ms
    end

    test "a route without a check by this node, or with a failed one, stays as it is", ctx do
      opts = start_replica(ctx, "one")
      :ok = RouteSync.watch(self(), opts)

      for {at, epoch} <- [{nil, 1}, {0, 2}] do
        route = seed_route(opts, %{endpoint_verified_at_ms: at, route_epoch: epoch})
        # The new grant itself.
        assert_receive {:mesh_route_verified, @route_id}, 1_000
        assert_ignored(opts, [hint(route, 0)])
        assert verified_at_after(opts) == at
      end
    end

    test "a parked route and a killed tenant stay as they are, and a retired route stays gone", ctx do
      opts = start_replica(ctx, "one")
      :ok = RouteSync.watch(self(), opts)

      parked = seed_route(opts, Map.put(aged(10_000), :parked, true))
      assert_receive {:mesh_route_verified, @route_id}, 1_000
      assert_ignored(opts, [hint(parked, 0)])

      live = seed_route(opts, Map.put(aged(10_000), :route_epoch, 2))
      assert_receive {:mesh_route_verified, @route_id}, 1_000
      {:ok, _} = RouteSync.kill_tenant("t", opts)
      # The grant is still in the table, and only the deny refuses it.
      assert_ignored(opts, [hint(live, 0)])

      {:ok, _} = RouteSync.revoke_route("t", @route_id, opts)
      send(opts[:route_sync], hint(live, 0))
      :sys.get_state(opts[:route_sync])
      assert :ets.lookup(opts[:route_table], @route_id) == []
      refute_receive {:mesh_route_verified, _}, 50
    end

    test "endpoint_ttl_ms: 0 neither sends nor takes a result", ctx do
      opts = start_replica(ctx, "one", endpoint_ttl_ms: 0)
      route = seed_route(opts, aged(10_000))
      :ok = RouteSync.watch(self(), opts)
      assert_ignored(opts, [hint(route, 0)])

      join_as_peer(ctx, opts)
      advertise(opts, %{@endpoint_freshness => true})
      check(route, opts)
      assert_receive {:mesh_route_verified, @route_id}, 1_000
      refute_receive {:endpoint_verified, _, _, _, _, _, _}, 50
    end

    test "a result of a peer cannot hide the failure of a check that runs here", ctx do
      opts = start_replica(ctx, "one")
      route = seed_route(opts, aged(10_000))
      parent = self()

      ControlledRuntime.update(ctx.agent, fn state ->
        %{
          state
          | resolve_fn: fn _, _, _ ->
              send(parent, {:in_flight, self()})

              receive do
                :fail -> {:error, :not_found}
              end
            end
        }
      end)

      :ok = RouteSync.refresh_endpoint_async(route, opts)
      assert_receive {:in_flight, worker}, 1_000
      assert_ignored(opts, [hint(route, 0)])
      send(worker, :fail)

      wait_until(fn ->
        match?(
          {:ok, %{upstream_url: nil, endpoint_verified_at_ms: 0, route_epoch: 2}},
          RouteSync.lookup_route(@route_id, opts)
        )
      end)

      # The epoch of the message is now old.
      assert_ignored(opts, [hint(route, 0)])
    end

    test "a peer that leaves, retires or gets a new PID must name the capability again", ctx do
      opts = start_replica(ctx, "one")
      route = seed_route(opts, aged(10_000))
      known = %{@endpoint_freshness => true}

      first = forwarder(self())
      join_as_peer(ctx, opts, first)
      advertise(opts, known, first)
      assert freshness_peers(opts) == MapSet.new([first])
      Process.exit(first, :kill)
      wait_until(fn -> freshness_peers(opts) == MapSet.new() end)

      second = forwarder(self())
      join_as_peer(ctx, opts, second)
      assert freshness_peers(opts) == MapSet.new()
      check(route, opts)
      refute_receive {:peer, _, {:endpoint_verified, _, _, _, _, _, _}}, 50
      advertise(opts, known, second)
      assert freshness_peers(opts) == MapSet.new([second])
      check(route, opts)
      assert_receive {:peer, ^second, {:endpoint_verified, @route_id, 1, _, _, _, _}}, 1_000

      send(opts[:route_sync], {:mesh_peer_retired, {second, "second"}})
      assert freshness_peers(opts) == MapSet.new()
      # A late pull of a peer that is no longer a member does not add it.
      advertise(opts, known, second)
      assert freshness_peers(opts) == MapSet.new()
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
