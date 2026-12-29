defmodule Mesh.Ingress.EnvoyControl do
  @moduledoc """
  The control plane of `libmesh_envoy.so`. `Mesh.StreamProxy` carries a stream
  in this VM. With the opt-in `envoy_module`, Envoy carries it, and this process
  decides how long. `envoy-module/README.md` has the protocol and the grant.

      RouteSync, Policy  ->  EnvoyControl  ->  Unix socket  ->  module
      cold request       ->  mint_grant/3  ->  signed header ->  module
      warm request       ->  module, from its copy of the facts below

  ## Lease

  The module connects and sends `hello`. It then gets a new key and a lease with
  a new epoch. The lease lasts for the rest of the `RouteSync` authority, and
  the same heartbeat as in `Mesh.StreamProxy` extends it. When it lapses, or the
  connection ends, the module cuts every stream and refuses every request.

  ## Cuts

  | Event                      | Cut                                     |
  | -------------------------- | --------------------------------------- |
  | Tombstone                  | Its route, principal or tenant          |
  | Changed or removed route   | The route                               |
  | New policy version         | Each stream that lost an edge           |
  | Lapse, stop, lost socket   | Every stream, and the lease ends        |

  Without `fast_path`, a new policy cuts every stream: this process does not know
  the principals of the open streams. That is fail-closed (MESH-8), and clients
  connect again.

  ## Facts for the warm path

  With `fast_path`, the module decides a warm request itself. Before each lease it
  gets the settings, the cookie keys, the policy, the denies and the routes, in
  this order. Later messages keep them current:

  | Event                          | Message                                |
  | ------------------------------ | -------------------------------------- |
  | New route or verified endpoint | `route_upsert`                         |
  | Changed route                  | `route_delete`, `cut`, `route_upsert`  |
  | Tombstone                      | `tombstone`                            |
  | New policy version             | `policy`                               |
  | Verified bearer token          | `caller_cache_put`                     |

  A changed route needs that order. After `route_delete` no warm request opens a
  stream of the old route, so `cut` misses none and hits none of the new route.
  The module gets no route that Envoy cannot serve, and such a request takes the
  cold path. The module forgets all facts with its lease.

  The module ends a connection with a line above 8 MiB, and the next connection
  would get the same line. So no fact is that long:

  | Fact                                 | Result                                |
  | ------------------------------------ | ------------------------------------- |
  | A route or a caller above 256 KiB    | Its requests take the cold path       |
  | Many routes                          | 1 MiB of them in the `route_snapshot` |
  |                                      | and a `route_upsert` for each other   |
  | Settings, keys or policy above 8 MiB | A lease without facts, so all         |
  |                                      | requests take the cold path           |

  A lease without facts has the cuts of a mesh without `fast_path`. The next
  policy that fits starts a lease with facts again.

  A cut also refuses the matching grants from before it. A grant therefore takes
  its time first and checks route, principal and policy after it. If the check
  misses a change, the cut for that change is later than the grant.

  A cut must not refuse the grants from after it. The first grant of a route thus
  waits until the module applied all earlier cuts. A `lookup_handle` proves that,
  because the module answers in order. The table then has a row for the route, and
  later requests do not call this process.

  ## Metrics

  The module sends `stats` after each lease, cut and expiry, and when a scrape
  asks for them. They have the open streams, and since the last `stats` the cuts,
  the time of each cut and the warm requests. The cuts go to the same telemetry
  event as those of `Mesh.StreamProxy`, and the requests to that of `Mesh.Router`.
  """
  use GenServer
  require Logger
  alias Mesh.{Keys, Metrics, Policy, Principal, RouteSync, StreamProxy}
  alias Mesh.Ingress.{Browser, CallerCache, Headers}

  # The module refuses a grant that lives longer.
  @grant_ms 5_000
  @reply_ms 2_000
  @recheck_ms 1_000
  @max_line 65_536
  @max_handle 128
  # No charge handle has this value.
  @barrier "barrier"
  @hour_us 3_600_000_000
  # The module refuses a longer line.
  @max_message 8 * 1024 * 1024
  # The facts of one route or caller, and all routes of the snapshot.
  @max_fact 256 * 1024
  @max_snapshot 1024 * 1024

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @spec enabled?(keyword()) :: boolean()
  def enabled?(opts) do
    match?(
      %{wedges: %{ingress: %{enabled: true, envoy_module: %{enabled: true}}}},
      opts[:config]
    )
  end

  @doc "Whether the module decides warm requests itself."
  @spec fast_path?(keyword()) :: boolean()
  def fast_path?(opts), do: enabled?(opts) and setting(opts, :envoy_module)[:fast_path] == true

  @doc """
  Gives the module a verified caller for `ttl_ms`. `digest` is the HMAC of the
  bearer token. This process never sees the token.
  """
  @spec put_caller(binary(), Principal.t(), pos_integer(), keyword()) :: :ok
  def put_caller(digest, principal, ttl_ms, opts) do
    if fast_path?(opts) do
      message = %{
        type: "caller_cache_put",
        token_hmac_b64: Base.encode64(digest),
        cache_expires_at_ms: clock() + ttl_ms,
        principal: %{
          tenant_id: principal.tenant_id,
          actor_id: principal.actor_id,
          actor_uid: Principal.actor_uid(principal),
          zone: principal.zone,
          groups: principal.groups,
          runtime_binding: principal.runtime_binding,
          expires_at_ms: DateTime.to_unix(principal.expires_at, :millisecond)
        }
      }

      GenServer.cast(server(opts), {:caller, message})
    end

    :ok
  end

  def renew_lease(server \\ __MODULE__) do
    {control, sync} = GenServer.call(server, :authority)
    fresh_at = RouteSync.authority_time(route_sync: sync)
    GenServer.call(control, {:renew, fresh_at})
  catch
    :exit, _ -> :expired
  end

  def expire_lease(server \\ __MODULE__), do: GenServer.call(server, :expire)

  @doc "True when Envoy has a lease and this process can sign grants for it."
  def lease_valid?(server \\ __MODULE__), do: GenServer.call(server, :valid)

  @doc """
  The open streams in Envoy. It also collects the cuts that Envoy did not report
  yet. If Envoy does not answer, this is the last known number.
  """
  def active_stream_count(server \\ __MODULE__),
    do: GenServer.call(server, :count, @reply_ms + 1_000)

  @doc """
  The value of `x-mesh-envoy-grant` for an allowed request. `:revoked` means that
  the decision is not current any more.
  """
  @spec mint_grant(map(), map(), keyword()) ::
          {:ok, String.t()} | :expired | :revoked | :invalid
  def mint_grant(request, %{route: route, principal: principal} = decision, opts) do
    with :ok <- valid(request),
         {:ok, lease} <- bind(table(opts), route, opts, 3) do
      [handle] = Headers.values(decision.set_headers, "x-mesh-charge-handle")
      [csp] = Headers.values(decision.response_headers, "content-security-policy")
      # This can wait for DNS, so do it before the clock starts.
      upstream = upstream(route, opts)
      expires_at = clock() + @grant_ms

      if StreamProxy.allowed?(route, principal, opts) do
        # The module checks each policy itself with the warm path.
        zone = if fast_path?(opts), do: %{owner_zone: route.owner_zone}, else: %{}

        seal(lease, request, expires_at, Map.merge(zone, %{
          route_id: route.route_id,
          route_epoch: route.route_epoch,
          tenant_id: route.tenant_id,
          owner_actor_uid: route.owner_actor_uid,
          activation_id: route.activation_id,
          runtime_ref: route[:runtime_ref],
          principal: %{
            actor_id: principal.actor_id,
            actor_uid: Principal.actor_uid(principal),
            zone: principal.zone,
            expires_at_ms: DateTime.to_unix(principal.expires_at, :millisecond)
          },
          charge_handle: handle,
          upstream: upstream,
          csp: csp,
          challenge: nil
        }))
      else
        :revoked
      end
    end
  end

  @doc """
  A grant that makes the module answer with `denial`. `ext_authz` treats a 200 as
  an allow and discards its body, so a 200 page needs this path.
  """
  @spec mint_challenge(map(), map(), keyword()) :: {:ok, String.t()} | :expired | :invalid
  def mint_challenge(request, denial, opts) do
    with :ok <- valid(request),
         {:ok, lease} <- lease(table(opts), opts) do
      headers = for {name, value} <- denial.headers, do: [String.downcase(name, :ascii), value]
      challenge = %{status: denial.status, headers: headers, body: denial.body}
      seal(lease, request, clock() + @grant_ms, %{challenge: challenge})
    end
  end

  @doc """
  Finds the open Envoy stream whose upstream request carried this charge handle.
  The answer has the shape of `Mesh.StreamProxy.lookup_charge_handle/2`. Envoy
  does not know the groups of the principal, so they are empty.
  """
  @spec lookup_charge_handle(String.t(), keyword()) :: {:ok, map()} | :error
  def lookup_charge_handle(handle, opts \\ [])

  def lookup_charge_handle(handle, opts)
      when is_binary(handle) and byte_size(handle) in 1..@max_handle do
    if String.valid?(handle),
      do: GenServer.call(server(opts), {:charge_handle, handle}, @reply_ms + 1_000),
      else: :error
  catch
    :exit, _ -> :error
  end

  def lookup_charge_handle(_, _), do: :error

  # JSON has no other bytes, and the module refuses them too.
  defp valid(request) do
    if Enum.all?([request.method, request.host, request.path], &String.valid?/1),
      do: :ok,
      else: :invalid
  end

  defp seal({epoch, kid, key}, request, expires_at, fields) do
    signed =
      %{
        kid: kid,
        jti: Base.url_encode64(:crypto.strong_rand_bytes(18), padding: false),
        exp_ms: expires_at,
        epoch: epoch,
        method: request.method,
        host: request.host,
        path: request.path
      }
      |> Map.merge(fields)
      |> Jason.encode!()
      |> Base.url_encode64(padding: false)

    mac = :crypto.mac(:hmac, :sha256, key, signed)
    {:ok, signed <> "." <> Base.url_encode64(mac, padding: false)}
  end

  # The module answers 502 for an ORIGINAL_DST grant without an address.
  @no_upstream %{mode: "original_dst", addr: nil, host: nil}

  defp upstream(route, opts) do
    uri = URI.parse(route.upstream_url)

    cond do
      unsupported(uri, opts) ->
        @no_upstream

      setting(opts, :envoy_module)[:upstream_cluster_address] ->
        %{mode: "cluster", addr: nil, host: route[:hostname]}

      address = address(uri.host) ->
        %{mode: "original_dst", addr: socket_address(address, uri.port), host: route[:hostname]}

      true ->
        @no_upstream
    end
  end

  # Envoy has one static upstream configuration. Refuse a route that it cannot
  # serve, and never send an HTTPS route in plaintext.
  defp unsupported(uri, opts) do
    tls = opts |> setting(:upstream_tls) |> Map.values() |> Enum.any?()

    cond do
      uri.path not in [nil, "", "/"] -> "upstream_url has a path"
      uri.scheme == "https" and not tls -> "upstream_url is https without upstream_tls"
      uri.scheme != "https" and tls -> "upstream_url is http with upstream_tls"
      true -> nil
    end
  end

  defp setting(opts, key), do: (opts[:config] && opts[:config].wedges.ingress[key]) || %{}

  defp address(host) do
    name = String.to_charlist(host)

    Enum.find_value([:inet, :inet6], fn family ->
      case :inet.getaddr(name, family) do
        {:ok, address} -> address
        _ -> nil
      end
    end)
  end

  defp socket_address(address, port) when tuple_size(address) == 8,
    do: "[#{:inet.ntoa(address)}]:#{port}"

  defp socket_address(address, port), do: "#{:inet.ntoa(address)}:#{port}"

  # Returns the lease after the module applied each cut from before this route.
  defp bind(_, _, _, 0), do: :expired

  defp bind(table, route, opts, tries) do
    version = Policy.version(opts)

    with [{_, bound, ^version, ready_at}] when is_integer(ready_at) <-
           read(table, {:route, route.route_id}, opts),
         true <- RouteSync.same_grant?(bound, route) do
      # A cut also refuses the grants of its own millisecond.
      if clock() <= ready_at, do: Process.sleep(1)
      lease(table, opts)
    else
      _ ->
        with :ok <- GenServer.call(server(opts), {:bind, route}),
             do: bind(table, route, opts, tries - 1)
    end
  end

  defp lease(table, opts) do
    with [{:lease, epoch, kid, key, deadline}] <- read(table, :lease, opts),
         true <- now() < deadline do
      {:ok, {epoch, kid, key}}
    else
      _ -> :expired
    end
  end

  defp read(table, key, opts) do
    :ets.lookup(table, key)
  rescue
    ArgumentError -> unavailable(opts)
  end

  # The identifier ends with its process, so one request never reads the table
  # of a successor.
  defp table(opts) do
    case :ets.whereis(server(opts)) do
      :undefined -> unavailable(opts)
      table -> table
    end
  end

  defp unavailable(opts), do: exit({:noproc, {__MODULE__, :lease, [server(opts)]}})
  defp server(opts), do: opts[:envoy_control] || __MODULE__
  defp now, do: System.monotonic_time(:millisecond)
  defp wall_time, do: System.system_time(:millisecond)
  # The module reads the same clock. System.system_time/1 corrects it slowly.
  defp clock, do: :os.system_time(:millisecond)

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)

    opts =
      Keyword.merge(opts,
        route_sync: opts[:route_sync] || RouteSync,
        route_table: opts[:route_table] || :mesh_route_sync,
        table: opts[:policy_table] || opts[:table] || :mesh_policy_store
      )

    name = opts[:name] || __MODULE__
    path = opts[:control_socket] || setting(opts, :envoy_module)[:control_socket]

    with {:ok, listener} <- listen(path) do
      sync = GenServer.whereis(opts[:route_sync])
      ref = Process.monitor(sync)
      fast = fast_path?(opts)
      :ok = if fast, do: RouteSync.watch(self(), opts), else: RouteSync.subscribe(self(), opts)

      handler = {__MODULE__, name}
      :telemetry.detach(handler)
      :ok = :telemetry.attach(handler, [:mesh, :policy, :reload], &__MODULE__.on_policy/4, self())

      ttl = opts[:lease_ttl_ms] || 20_000
      control = self()

      workers =
        [spawn_link(fn -> accept(listener, control) end)] ++
          if(opts[:auto_renew], do: [StreamProxy.heartbeat(control, sync, opts, ttl)], else: [])

      state = %{
        # {:lease, epoch, key ID, key, deadline}, when the module has it, and
        # {{:route, ID}, route, policy version, clock/0 or {:pending, request ID}}.
        table: :ets.new(name, [:named_table, :protected, read_concurrency: true]),
        opts: opts,
        path: path,
        # Closing the listener is the job of the VM: this process owns it.
        listener: listener,
        workers: workers,
        handler: handler,
        authority: sync,
        sync: ref,
        ttl: ttl,
        disabled: false,
        deadline: nil,
        timer: nil,
        socket: nil,
        greeted: false,
        epoch: nil,
        published: false,
        last_epoch: 0,
        skip: 0,
        active: 0,
        requests: 0,
        # Request ID => {timer, question}
        pending: %{},
        version: Policy.version(opts),
        recheck: nil,
        # The configuration has the warm path, and the module has the facts for it.
        fast: fast,
        warm: false,
        # Route ID => the route as the module knows it.
        sent: %{},
        # The hash of the settings and keys that the module has.
        settings: nil
      }

      {:ok, renew(state, RouteSync.authority_time(opts))}
    else
      {:error, reason} -> {:stop, {:control_socket, path, reason}}
    end
  end

  # A rename replaces the socket of an earlier process in one step. Nobody can
  # connect before the mode is set, because nobody knows the first name.
  defp listen(path) do
    first = path <> ".new"
    _ = File.rm(first)

    options = [
      :binary,
      ifaddr: {:local, first},
      packet: :line,
      buffer: 2 * @max_line,
      active: false,
      # A module that does not read must not stop this process.
      send_timeout: 1_000,
      send_timeout_close: true
    ]

    with {:ok, listener} <- :gen_tcp.listen(0, options),
         :ok <- File.chmod(first, 0o600),
         :ok <- File.rename(first, path),
         do: {:ok, listener}
  end

  defp accept(listener, control) do
    case :gen_tcp.accept(listener) do
      {:ok, socket} ->
        with :ok <- :gen_tcp.controlling_process(socket, control),
             do: send(control, {:connected, socket})

      {:error, :closed} ->
        exit(:closed)

      # Such as no free file descriptor.
      {:error, _} ->
        Process.sleep(100)
    end

    accept(listener, control)
  end

  @impl true
  def terminate(_, state) do
    :telemetry.detach(state.handler)
    expire(state)
    _ = File.rm(state.path)
    :ok
  end

  @doc false
  def on_policy(_, _, metadata, control) do
    if metadata[:result] == :ok, do: send(control, :policy_reload)
  end

  @impl true
  def handle_cast({:heartbeat, fresh_at}, state) do
    if state.disabled,
      do: {:noreply, state},
      else: {:noreply, renew(state, fresh_at)}
  end

  def handle_cast({:caller, message}, state) do
    {size, _} = line = encode(message)

    if state.warm and state.epoch != nil and size <= @max_fact,
      do: {:noreply, tell(state, line)},
      else: {:noreply, state}
  end

  @impl true
  def handle_call(:authority, _, state), do: {:reply, {self(), state.authority}, state}

  def handle_call({:renew, fresh_at}, _, state) do
    state = renew(%{state | disabled: false}, fresh_at)
    {:reply, if(valid?(state), do: :ok, else: :expired), state}
  end

  def handle_call(:expire, _, state), do: {:reply, :ok, expire(%{state | disabled: true})}
  def handle_call(:valid, _, state), do: {:reply, valid?(state) and state.published, state}

  def handle_call({:bind, route}, from, state) do
    # Also cuts the streams of an older grant of this route.
    state = state |> policy() |> sync_route(route.route_id)

    cond do
      not valid?(state) or is_nil(state.epoch) ->
        {:reply, :expired, state}

      not current?(route, state) ->
        {:reply, :revoked, state}

      true ->
        case :ets.lookup(state.table, {:route, route.route_id}) do
          [{_, bound, _, ready_at}] ->
            if RouteSync.same_grant?(bound, route),
              do: join(state, ready_at, from),
              else: {:noreply, state |> cut_route(route.route_id, "route_changed") |> admit(route, from)}

          [] ->
            {:noreply, admit(state, route, from)}
        end
    end
  end

  def handle_call({:charge_handle, handle}, from, state),
    do: {:noreply, ask(state, handle, {:handle, from})}

  # The module answers in order, so its stats arrive before the barrier.
  def handle_call(:count, from, state) do
    state = tell(state, %{type: "stats"})
    {:noreply, ask(state, @barrier, {:count, from, state.active})}
  end

  # Another request already waits for the module to apply the same cuts.
  defp join(state, {:pending, id}, from) do
    pending =
      Map.update!(state.pending, id, fn {timer, {:bind, route_id, waiting}} ->
        {timer, {:bind, route_id, [from | waiting]}}
      end)

    {:noreply, %{state | pending: pending}}
  end

  defp join(state, _, _), do: {:reply, :ok, state}

  defp admit(state, route, from) do
    if reason = unsupported(URI.parse(route.upstream_url), state.opts) do
      Logger.warning("envoy_module cannot serve route #{route.route_id}: #{reason}")
    end

    row = {{:route, route.route_id}, route, state.version, {:pending, state.requests + 1}}
    :ets.insert(state.table, row)
    ask(state, @barrier, {:bind, route.route_id, [from]})
  end

  @impl true
  def handle_info({:connected, socket}, state) do
    state = drop(state, "a new connection")

    case :inet.setopts(socket, active: true) do
      :ok -> {:noreply, %{state | socket: socket}}
      _ -> {:noreply, state}
    end
  end

  def handle_info({:tcp, socket, line}, %{socket: socket} = state) do
    case Jason.decode(line) do
      {:ok, %{"type" => "hello", "v" => 1}} when not state.greeted ->
        Logger.info("envoy_module: connected")
        {:noreply, announce(%{state | greeted: true})}

      {:ok, %{"type" => "handle_result", "req_id" => id, "open" => open} = result}
      when is_boolean(open) and state.greeted ->
        {:noreply, answer(state, id, result)}

      {:ok, %{"type" => "stats", "active_streams" => active, "cuts" => cuts} = stats}
      when is_integer(active) and active >= 0 and is_map(cuts) and state.greeted ->
        for {reason, count} <- cuts, is_integer(count) and count > 0, do: revoked(reason, count, state)
        measured(stats, state.opts)
        {:noreply, %{state | active: active}}

      # A warm request used an endpoint that is due for a check.
      {:ok, %{"type" => "refresh_endpoint", "route_id" => id}} when is_binary(id) and state.greeted ->
        with {:ok, route} <- RouteSync.lookup_route(id, state.opts),
             true <- RouteSync.endpoint_stale_revalidatable?(route, state.opts),
             do: RouteSync.refresh_endpoint_async(route, state.opts)

        {:noreply, state}

      # This includes stats that only a later version can read.
      {:ok, %{"type" => type}} when type not in ["hello", "handle_result"] and state.greeted ->
        {:noreply, state}

      _ ->
        {:noreply, drop(state, "an invalid message")}
    end
  end

  def handle_info({:tcp_closed, socket}, %{socket: socket} = state),
    do: {:noreply, drop(state, "it closed")}

  def handle_info({:tcp_error, socket, reason}, %{socket: socket} = state),
    do: {:noreply, drop(state, inspect(reason))}

  def handle_info({:unanswered, id}, state) do
    case state.pending do
      # Without an answer, no request can use the lease. The next connection
      # gets another one.
      %{^id => {_, {:lease, _, _}}} ->
        {:noreply, drop(state, "no answer")}

      %{^id => {_, question}} ->
        refuse(question)
        forget_pending(state.table, id, question)
        {:noreply, %{state | pending: Map.delete(state.pending, id)}}

      _ ->
        {:noreply, state}
    end
  end

  def handle_info({:DOWN, ref, _, _, _}, %{sync: ref} = state),
    do: {:stop, :shutdown, expire(state)}

  def handle_info({:EXIT, pid, reason}, state) do
    if pid in state.workers,
      do: {:stop, {:worker, reason}, state},
      else: {:noreply, state}
  end

  def handle_info({:mesh_tombstone, deny}, state) do
    case deny.kind do
      :route -> :ets.delete(state.table, {:route, deny.route_id})
      :tenant -> forget_tenant(state.table, deny.tenant_id)
      :principal -> :ok
    end

    {:noreply, deny(state, deny)}
  end

  def handle_info({:mesh_route_verified, id}, state), do: {:noreply, sync_route(state, id)}

  # RouteSync names each live grant that it replaced or removed. The new grant can
  # already have its row, and then bind made this cut.
  def handle_info({:mesh_route_changed, route_id}, state), do: {:noreply, check(state, route_id)}
  def handle_info(:policy_reload, state), do: {:noreply, policy(state)}

  # As in Mesh.StreamProxy: one full check covers the updates of a second.
  def handle_info({:mesh_route_update, _}, %{recheck: nil} = state),
    do: {:noreply, %{state | recheck: Process.send_after(self(), :recheck, @recheck_ms)}}

  def handle_info(:recheck, state) do
    ids =
      if state.warm do
        # A route of the table that the module does not have, or the reverse.
        Enum.uniq(Map.keys(state.sent) ++ Enum.map(RouteSync.list_routes(state.opts), & &1.route_id))
      else
        :ets.select(state.table, [{{{:route, :"$1"}, :_, :_, :_}, [], [:"$1"]}])
      end

    {:noreply, Enum.reduce(ids, policy(%{state | recheck: nil}), &check(&2, &1))}
  end

  def handle_info({:timeout, timer, :lease}, %{timer: timer} = state),
    do: {:noreply, expire(state)}

  def handle_info(_, state), do: {:noreply, state}

  # ---- cuts ----

  # Mesh.StreamProxy has one reason for both.
  defp revoked(reason, count, state) when reason in ["route_changed", "policy_reload"],
    do: revoked("revoked", count, state)

  defp revoked(reason, count, state) do
    :telemetry.execute([:mesh, :stream_proxy, :revocation], %{count: count}, %{
      reason: reason,
      metrics_table: state.opts[:metrics_table]
    })
  end

  # An older module sends neither. The end of a cut can come after its count.
  defp measured(stats, opts) do
    with %{"cut_ms" => times} when is_list(times) <- stats do
      for time <- times, is_integer(time) and time >= 0 do
        :telemetry.execute([:mesh, :stream_proxy, :revocation], %{count: 0, cut_ms: time}, %{
          metrics_table: opts[:metrics_table]
        })
      end
    end

    with %{"warm_requests" => requests} when is_map(requests) <- stats do
      for {status, count} <- requests, is_integer(count) and count > 0,
          do: Metrics.request(:ingress, :fast_path, status, opts, count)
    end
  end

  defp subject(:route), do: [:tenant_id, :route_id]
  defp subject(:principal), do: [:tenant_id, :actor_uid]
  defp subject(:tenant), do: [:tenant_id]

  defp policy(state) do
    case Policy.version(state.opts) do
      version when version == state.version ->
        state

      version ->
        # The next grant of each route waits until the module has this policy.
        forget_routes(state.table)
        state = %{state | version: version}
        {size, _} = line = if state.fast, do: encode(policy_message(state)), else: {0, []}

        cond do
          not state.fast -> cut(state, %{scope: :all}, :policy_reload)
          is_nil(state.epoch) -> state
          state.warm and size <= @max_message -> tell(state, line)
          # The module would check a grant against the policy that it has.
          true -> state |> cut(%{scope: :all}, :policy_reload) |> restart()
        end
    end
  end

  defp check(%{warm: true} = state, route_id), do: sync_route(state, route_id)

  defp check(state, route_id) do
    with [{_, bound, _, _}] <- :ets.lookup(state.table, {:route, route_id}),
         true <- current?(bound, state) do
      state
    else
      _ ->
        :ets.delete(state.table, {:route, route_id})
        cut_route(state, route_id, "route_changed")
    end
  end

  defp cut_route(state, route_id, reason),
    do: cut(state, %{scope: :route, route_id: route_id}, reason)

  defp cut(state, subject, reason) do
    reason = if is_atom(reason) or is_binary(reason), do: to_string(reason), else: "revoked"
    tell(state, Map.merge(subject, %{type: "cut", reason: reason}))
  end

  # ---- facts for the warm path ----

  # In their order. The caller sends the lease after them.
  defp facts(%{fast: false} = state), do: state

  defp facts(state) do
    {hash, settings} = setting_lines(state.opts)
    lines = settings ++ [encode(policy_message(state))]

    if Enum.any?(lines, &too_long?/1) do
      Logger.warning(
        "envoy_module: the settings or policy #{state.version} are above #{@max_message} bytes, " <>
          "so fast_path is off and each request asks the control plane"
      )

      %{state | warm: false}
    else
      denies = for deny <- RouteSync.list_denies(state.opts), do: tombstone(deny)
      routes = RouteSync.list_routes(state.opts)
      {first, rest} = routes |> Enum.flat_map(&messages(&1, state)) |> snapshot()
      later = for {_, route} <- rest, do: %{type: "route_upsert", route: route}

      lines
      |> Enum.concat(denies)
      |> Enum.concat([%{type: "route_snapshot", routes: first} | later])
      |> Enum.reduce(%{state | warm: true, settings: hash}, &tell(&2, &1))
      |> Map.put(:sent, Map.new(routes, &{&1.route_id, &1}))
    end
  end

  # The routes that fit in the snapshot, and the others.
  defp snapshot(routes, room \\ @max_snapshot, first \\ [])

  defp snapshot([{size, route} | rest], room, first) when size < room,
    do: snapshot(rest, room - size - 1, [route | first])

  defp snapshot(rest, _, first), do: {Enum.reverse(first), rest}

  # The keys and the secret of the caller cache change when their owner starts
  # again.
  defp settings(%{warm: false} = state), do: state

  defp settings(state) do
    {hash, lines} = setting_lines(state.opts)

    cond do
      hash == state.settings -> state
      Enum.any?(lines, &too_long?/1) -> restart(state)
      true -> Enum.reduce(lines, %{state | settings: hash}, &tell(&2, &1))
    end
  end

  defp setting_lines(opts) do
    messages = [config_message(opts), jwks_message(opts)]
    hash = :crypto.hash(:sha256, :erlang.term_to_binary(messages, [:deterministic]))
    {hash, Enum.map(messages, &encode/1)}
  end

  defp too_long?({size, _}), do: size > @max_message

  # The module forgets its facts only with their lease.
  defp restart(state) do
    forget_lease(state.table)
    state = tell(state, %{type: "expire"})
    announce(%{state | epoch: nil, published: false, sent: %{}})
  end

  defp config_message(opts) do
    ingress = opts[:config].wedges.ingress
    {ttl, swr} = RouteSync.endpoint_windows(opts)
    key = CallerCache.key(opts)

    %{
      type: "fast_path_config",
      enabled: true,
      sandbox_domain: opts[:sandbox_domain] || ingress.sandbox_domain,
      auth_host: ingress.auth_host,
      shard: opts[:shard] || "a",
      route_id_format: ingress.route_id_format,
      named_routes_enabled: ingress.named_routes.enabled,
      mesh_issuer: ingress.mesh_issuer,
      interstitial_enabled: ingress.interstitial_enabled,
      caller_cache_ttl_ms: if(key, do: CallerCache.ttl_ms(opts), else: 0),
      # RouteSync serves no stale endpoint without a TTL.
      endpoint_swr_ms: if(ttl > 0, do: swr, else: 0),
      pseudonym_key_b64: Base.encode64(Headers.pseudonym_key(opts)),
      caller_cache_key_b64: key && Base.encode64(key),
      local_dev_only: ingress.local_dev_only,
      upstream_mode: if(ingress.envoy_module.upstream_cluster_address, do: "cluster", else: "original_dst")
    }
  end

  # Without keys, each cookie takes the cold path.
  defp jwks_message(opts) do
    keys =
      for {kid, jwk} <- Keys.mesh_jwt_keys(opts[:keys_server] || Keys) do
        {_, %{"x" => x}} = JOSE.JWK.to_public_map(jwk)
        %{kid: kid, public_b64: x |> Base.url_decode64!(padding: false) |> Base.encode64()}
      end

    %{type: "jwks", keys: keys}
  catch
    :exit, _ -> %{type: "jwks", keys: []}
  end

  defp policy_message(state), do: Map.put(Policy.edges(state.opts), :type, "policy")

  # The end of an owner is no revocation. The route can come back with that owner.
  defp deny(state, %{kind: :route, reason: :lease_expired} = deny),
    do: state |> sync_route(deny.route_id) |> cut_denied(deny)

  defp deny(%{warm: true, epoch: epoch} = state, deny) when epoch != nil do
    gone =
      case deny.kind do
        :route -> [deny.route_id]
        :tenant -> for {id, %{tenant_id: tenant}} <- state.sent, tenant == deny.tenant_id, do: id
        :principal -> []
      end

    state = tell(state, tombstone(deny))

    # The tombstone removed these. One of them can be newer than the tombstone.
    Enum.reduce(gone, %{state | sent: Map.drop(state.sent, gone)}, &sync_route(&2, &1))
  end

  defp deny(state, deny), do: cut_denied(state, deny)

  defp cut_denied(state, deny) do
    subject = Map.reject(Map.take(deny, subject(deny.kind)), fn {_, value} -> is_nil(value) end)
    subject = Map.merge(subject, %{scope: deny.kind, started_ms: started(deny)})
    cut(state, subject, deny[:reason] || deny.kind)
  end

  # As in Mesh.StreamProxy, the time of a cut includes the way of its revocation
  # to this node.
  defp started(deny), do: if(is_integer(deny[:emitted_at_ms]), do: max(deny.emitted_at_ms, 0))

  defp tombstone(deny) do
    expiry = deny[:expires_at_ms]

    deny
    |> Map.take(subject(deny.kind))
    |> Map.merge(%{
      type: "tombstone",
      kind: deny.kind,
      reason: to_string(deny[:reason] || deny.kind),
      started_ms: started(deny),
      expires_at_ms: if(is_integer(expiry), do: expiry)
    })
  end

  # Gives the module the current form of one route.
  defp sync_route(%{warm: true, epoch: epoch} = state, id) when epoch != nil do
    sent = state.sent[id]

    case RouteSync.lookup_route(id, state.opts) do
      {:ok, ^sent} ->
        state

      {:ok, route} ->
        changed = sent != nil and not RouteSync.same_grant?(sent, route)
        state = if changed, do: withdraw(state, id), else: state

        state =
          case messages(route, state) do
            [{_, message}] -> tell(state, %{type: "route_upsert", route: message})
            # The module can have a form of this grant that did fit.
            [] when is_map_key(state.sent, id) -> tell(state, %{type: "route_delete", route_id: id})
            [] -> state
          end

        put_in(state.sent[id], route)

      _ ->
        if sent, do: withdraw(state, id), else: state
    end
  end

  defp sync_route(state, _), do: state

  defp withdraw(state, id) do
    :ets.delete(state.table, {:route, id})

    %{state | sent: Map.delete(state.sent, id)}
    |> tell(%{type: "route_delete", route_id: id})
    |> cut_route(id, "route_changed")
  end

  # One message with its size, or none for a route that only the cold path can
  # serve.
  defp messages(route, state) do
    with true <- RouteSync.http_url?(route.upstream_url),
         uri = URI.parse(route.upstream_url),
         nil <- unsupported(uri, state.opts) do
      {size, line} =
        encode(%{
          route_id: route.route_id,
          hostname: route.hostname,
          shard: route.shard,
          tenant_id: route.tenant_id,
          owner_actor_uid: route.owner_actor_uid,
          owner_zone: route.owner_zone,
          route_epoch: route.route_epoch,
          activation_id: route.activation_id,
          runtime_ref: route[:runtime_ref],
          upstream_addr: literal(uri),
          parked: route.parked,
          allow_iframe_embed: route.allow_iframe_embed,
          interstitial_enabled: route.interstitial_enabled,
          allow_principals: route[:allow_principals],
          allow_zones: route[:allow_zones],
          allow_groups: route[:allow_groups],
          owner_binding: with({_, _, _} = binding <- RouteSync.owner_binding(route), do: Tuple.to_list(binding)),
          binding_id: RouteSync.binding_id(route),
          csp: Browser.iframe_csp(route),
          endpoint_expires_at_ms: RouteSync.endpoint_expires_at(route, state.opts)
        })

      if size > @max_fact and not is_map_key(state.sent, route.route_id) do
        Logger.warning(
          "envoy_module: route #{route.route_id} has #{size} bytes, above #{@max_fact}, " <>
            "so each request for it asks the control plane"
        )
      end

      if size > @max_fact, do: [], else: [{size, Jason.Fragment.new(line)}]
    else
      _ -> []
    end
  end

  # A name can get another address at any time, so only the cold path resolves it.
  # It also must not make this process wait for DNS.
  defp literal(uri) do
    case :inet.parse_strict_address(String.to_charlist(uri.host)) do
      {:ok, address} -> socket_address(address, uri.port)
      _ -> nil
    end
  end

  defp current?(route, state) do
    case RouteSync.lookup_route(route.route_id, state.opts) do
      {:ok, current} -> RouteSync.same_grant?(route, current)
      _ -> false
    end
  end

  defp forget_routes(table), do: :ets.match_delete(table, {{:route, :_}, :_, :_, :_})

  defp forget_tenant(table, tenant) do
    for {key, %{tenant_id: ^tenant}, _, _} <- :ets.tab2list(table), do: :ets.delete(table, key)
  end

  defp forget_pending(table, id, {:bind, route_id, _}),
    do: :ets.match_delete(table, {{:route, route_id}, :_, :_, {:pending, id}})

  defp forget_pending(_, _, _), do: true

  # ---- lease ----

  defp valid?(state), do: state.deadline != nil and now() < state.deadline

  defp renew(state, fresh_at) do
    deadline = fresh_at + state.ttl
    state = if state.deadline && not valid?(state), do: expire(state), else: state

    cond do
      deadline <= now() ->
        expire(state)

      state.deadline && deadline <= state.deadline ->
        state

      true ->
        if state.timer, do: Process.cancel_timer(state.timer)
        timer = :erlang.start_timer(max(0, deadline - now()), self(), :lease)
        announce(%{state | deadline: deadline, timer: timer})
    end
  end

  # The module counts from the arrival of the line, so it gets the time that is
  # left and not the full TTL.
  defp announce(state) do
    ttl = if state.deadline, do: state.deadline - now(), else: 0

    cond do
      not state.greeted or ttl <= 0 ->
        state

      state.epoch ->
        if state.published, do: :ets.update_element(state.table, :lease, {5, state.deadline})
        # This can start another lease.
        state = settings(state)
        if state.epoch, do: tell(state, %{type: "lease", epoch: state.epoch, ttl_ms: ttl}), else: state

      true ->
        # A restart of this VM does not restart Envoy, so take the epoch from the
        # clock. If the clock went back, the module refuses the lease and `drop`
        # makes the next epoch higher.
        epoch = max(state.last_epoch + 1, System.system_time(:microsecond) + state.skip)
        kid = Integer.to_string(epoch)
        key = :crypto.strong_rand_bytes(32)

        %{state | epoch: epoch, last_epoch: epoch, published: false}
        |> tell(%{type: "grant_key", kid: kid, key_b64: Base.encode64(key)})
        |> facts()
        |> tell(%{type: "lease", epoch: epoch, ttl_ms: ttl})
        # A function keeps the key out of a crash report.
        |> ask(@barrier, {:lease, epoch, &{:lease, epoch, kid, key, &1}})
    end
  end

  defp expire(state) do
    forget_lease(state.table)
    if state.timer, do: Process.cancel_timer(state.timer)
    state = if state.epoch, do: tell(state, %{type: "expire"}), else: state
    %{state | deadline: nil, timer: nil, epoch: nil, published: false, sent: %{}}
  end

  defp forget_lease(table) do
    :ets.delete(table, :lease)
    forget_routes(table)
  end

  # ---- connection ----

  # The module cuts every stream when its connection ends.
  defp drop(%{socket: nil} = state, _), do: state

  defp drop(state, reason) do
    Logger.warning("envoy_module: disconnected: #{reason}")
    :gen_tcp.close(state.socket)
    forget_lease(state.table)

    skip =
      for {_, {timer, question}} <- state.pending, reduce: state.skip do
        skip ->
          Process.cancel_timer(timer)
          refuse(question)
          if elem(question, 0) == :lease, do: max(2 * skip, @hour_us), else: skip
      end

    %{
      state
      | socket: nil,
        greeted: false,
        epoch: nil,
        published: false,
        active: 0,
        pending: %{},
        sent: %{},
        skip: skip
    }
  end

  defp tell(%{greeted: false} = state, _), do: state

  defp tell(state, {_, line}) do
    case :gen_tcp.send(state.socket, [line, ?\n]) do
      :ok -> state
      {:error, reason} -> drop(state, inspect(reason))
    end
  end

  defp tell(state, message), do: tell(state, encode(message))

  # The size decides whether the module can read it.
  defp encode(message) do
    line = Jason.encode_to_iodata!(message)
    {IO.iodata_length(line), line}
  end

  defp ask(%{greeted: false} = state, _, question) do
    refuse(question)
    state
  end

  defp ask(state, handle, question) do
    id = state.requests + 1
    timer = Process.send_after(self(), {:unanswered, id}, @reply_ms)

    %{state | requests: id, pending: Map.put(state.pending, id, {timer, question})}
    |> tell(%{type: "lookup_handle", req_id: id, handle: handle})
  end

  defp refuse({:bind, _, waiting}), do: Enum.each(waiting, &GenServer.reply(&1, :expired))
  defp refuse({:handle, from}), do: GenServer.reply(from, :error)
  defp refuse({:count, from, last}), do: GenServer.reply(from, last)
  defp refuse({:lease, _, _}), do: :ok

  defp answer(state, id, result) do
    {entry, pending} = Map.pop(state.pending, id)
    state = %{state | pending: pending}

    case entry do
      nil ->
        state

      {timer, question} ->
        Process.cancel_timer(timer)
        answered(question, id, result, state)
    end
  end

  defp answered({:lease, epoch, row}, _, _, %{epoch: epoch} = state) do
    :ets.insert(state.table, row.(state.deadline))
    %{state | published: true, skip: 0}
  end

  # The lease ended in the meantime.
  defp answered({:lease, _, _}, _, _, state), do: state

  # A later cut can have removed the row. The request then binds again.
  defp answered({:bind, route_id, waiting}, id, _, state) do
    case :ets.lookup(state.table, {:route, route_id}) do
      [{key, _, _, {:pending, ^id}}] -> :ets.update_element(state.table, key, {4, clock()})
      _ -> :ok
    end

    Enum.each(waiting, &GenServer.reply(&1, :ok))
    state
  end

  defp answered({:handle, from}, _, result, state) do
    GenServer.reply(from, owner(result, state))
    state
  end

  defp answered({:count, from, _}, _, _, state) do
    GenServer.reply(from, state.active)
    state
  end

  # The stream was open when the module answered. Check again that it still may be.
  defp owner(%{"open" => true, "route_id" => route_id, "expires_at_ms" => expiry} = open, state)
       when is_binary(route_id) and is_integer(expiry) do
    with true <- expiry > wall_time(),
         {:ok, route} <- RouteSync.lookup_route(route_id, state.opts),
         true <- same_owner?(open, route),
         {:ok, principal} <- principal(open, expiry),
         true <- StreamProxy.permitted?(route, principal, state.opts),
         true <- valid?(state) do
      {:ok, %{principal: principal, route: route, stream_id: open["stream_id"]}}
    else
      _ -> :error
    end
  end

  defp owner(_, _), do: :error

  defp same_owner?(open, route) do
    Enum.all?(
      [:tenant_id, :route_epoch, :owner_actor_uid, :activation_id, :runtime_ref],
      &(open[Atom.to_string(&1)] == route[&1])
    )
  end

  defp principal(open, expiry) do
    %{"actor_id" => id, "actor_uid" => uid} = open

    # Only the UID of the binding is known here.
    binding =
      if uid != id, do: %{actor_uid: uid, activation_id: nil, runtime_ref: nil}

    with {:ok, expires_at} <- DateTime.from_unix(expiry, :millisecond) do
      {:ok,
       %Principal{
         tenant_id: open["tenant_id"],
         actor_id: id,
         zone: open["zone"],
         expires_at: expires_at,
         runtime_binding: binding
       }}
    end
  end
end
