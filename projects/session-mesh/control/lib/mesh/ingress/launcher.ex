defmodule Mesh.Ingress.Launcher do
  @moduledoc """
  Creates or wakes an actor named `<zone>/<name>` for a signed-in browser user.

  The replica that starts a launch keeps its result. A status token names that
  replica, so any replica can serve the status page. Losing the owner loses the
  token. A repeated launch of the same name returns the same actor.

  The app opens on the shortest host that the configuration permits: the alias
  `<name>`, then a word ID, then the hex ID that the runtime derives from the
  UID. An alias or word route copies the zone, the audience and the endpoint of
  the hex route, so a short name never permits more than the runtime does.
  """
  use GenServer
  alias Mesh.{Policy, Principal, Provisioner, RouteSync}
  alias Mesh.Ingress.{ExtAuthz, Hostname}

  # Route IDs of sandboxes are 32 hex digits, so this ID matches no sandbox.
  @auth_route "__auth__"
  @name ~r/\A[a-z0-9](?:[a-z0-9-]{0,46}[a-z0-9])?\z/
  @max_wait 4_000
  @sweep 30_000
  @mint_attempts 3

  # What a short route takes from the hex route of the same actor.
  @target [:service_url, :endpoint_name]
  @audience [:allow_principals, :allow_groups, :allow_zones]
  @grant [
           :owner_actor_uid,
           :owner_zone,
           :activation_id,
           :runtime_ref,
           :upstream_url,
           :upstream_protocol,
           :http2,
           :endpoint_verified_at_ms,
           :parked,
           :revocation_version,
           :allow_iframe_embed,
           :frame_ancestors,
           :interstitial_enabled
         ] ++ @target ++ @audience

  @type app :: %{
          required(:host) => String.t(),
          required(:uid) => String.t(),
          optional(:route_id) => String.t()
        }
  @type status :: :pending | {:ok, app()} | {:error, atom()}

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  defp server(opts), do: opts[:ingress_launcher] || opts[:server] || __MODULE__

  @doc "The route ID that binds a browser session to the auth host."
  def auth_route, do: @auth_route

  def enabled?(opts), do: launch_zones(opts) != []

  def valid_name?(name), do: is_binary(name) and Regex.match?(@name, name)

  @doc "The launch zones that the policy lets this principal discover and route to."
  @spec zones(Mesh.Principal.t(), keyword()) :: [String.t()]
  def zones(principal, opts), do: Enum.filter(launch_zones(opts), &allowed?(principal, &1, opts))

  defp launch_zones(opts), do: opts[:config].wedges.ingress.launch_zones

  defp allowed?(principal, zone, opts) do
    target = %{tenant_id: principal.tenant_id, zone: zone}
    Enum.all?([:discover, :route], &(Policy.authorize(principal, target, &1, opts) == :allow))
  end

  @doc """
  Check a principal against the route of a started app. The policy, the denies
  and the route can change while the app starts, so call this before a redirect.
  """
  @spec authorize_app(Principal.t(), String.t(), app(), keyword()) ::
          :ok | {:error, :forbidden | :unavailable}
  def authorize_app(principal, zone, %{host: host, uid: uid} = app, opts) do
    hex = hex_id(uid)
    # A replica of the previous release returns an app without a route ID.
    id = Map.get(app, :route_id, hex)
    # The runtime can answer slowly, so read the denies and the policy after it.
    route = lookup(id, principal, opts)

    cond do
      RouteSync.revoked?(principal.tenant_id, id, Principal.actor_uid(principal), opts) ->
        {:error, :forbidden}

      zone not in zones(principal, opts) ->
        {:error, :forbidden}

      true ->
        case route do
          {:ok, route} ->
            if route.hostname == host and owns?(route, principal, zone, uid),
              do: :ok,
              else: {:error, :forbidden}

          {:error, :revoked} ->
            {:error, :forbidden}

          # Only the runtime can say that a new app has no route yet. A short
          # name always has one.
          {:error, :not_found} ->
            if opts[:runtime_fallback] || id != hex, do: {:error, :unavailable}, else: :ok
        end
    end
  end

  # lookup_route/2 hides the route of another tenant when it gets a tenant. Read
  # the known route without one, so that owns?/4 refuses the conflict.
  defp lookup(id, principal, opts) do
    known = RouteSync.lookup_route(id, Keyword.drop(opts, [:tenant_id, :runtime_fallback]))

    if known == {:error, :not_found} and opts[:runtime_fallback] do
      scope = [tenant_id: principal.tenant_id, shard: opts[:shard] || "a"]
      RouteSync.lookup_route(id, Keyword.merge(opts, scope))
    else
      known
    end
  end

  defp owns?(route, principal, zone, uid) do
    route.tenant_id == principal.tenant_id and route.owner_zone == zone and
      route.owner_actor_uid == uid and ExtAuthz.audience?(route, principal)
  end

  defp hex_id(uid), do: String.replace(uid, "-", "")

  @doc "How long a launch request waits before it redirects to the status page."
  def wait_ms(opts), do: min(@max_wait, opts[:config].limits.wake_timeout_ms)

  @doc """
  Whether a launch of this principal would get a slot now. `launch/5` checks it
  again. Use this first, so that a refused launch takes no wake quota.
  """
  @spec check_capacity(Principal.t(), keyword()) :: :ok | {:error, :overloaded | :unavailable}
  def check_capacity(principal, opts) do
    GenServer.call(server(opts), {:capacity, {principal.tenant_id, principal.actor_id}})
  catch
    :exit, _ -> {:error, :unavailable}
  end

  @doc """
  Start a launch and wait for it up to `wait` milliseconds. The caller must have
  checked the zone against `zones/2` and the name against `valid_name?/1`.
  """
  @spec launch(Mesh.Principal.t(), String.t(), String.t(), non_neg_integer(), keyword()) ::
          {:ok, app()} | {:pending, String.t()} | {:error, atom()}
  def launch(principal, zone, name, wait, opts) do
    entry = %{
      tenant_id: principal.tenant_id,
      actor_id: principal.actor_id,
      zone: zone,
      name: name,
      status: :pending
    }

    ingress = opts[:config].wedges.ingress

    shard = opts[:shard] || "a"
    known = [:config, :route_sync, :route_table, :runtime, :stub, :runtime_pool]

    target = %{
      shard: shard,
      domain: opts[:sandbox_domain] || ingress.sandbox_domain,
      provisioner: Keyword.take(opts, [:provisioner]),
      alias: alias?(principal, zone, name, ingress, opts),
      words: ingress.route_id_format == :words,
      reserved: Hostname.reserved_aliases(ingress),
      routes:
        [tenant_id: principal.tenant_id, shard: shard, runtime_fallback: true] ++
          Keyword.take(opts, known)
    }

    GenServer.call(server(opts), {:launch, entry, target, wait}, wait + 5_000)
  catch
    :exit, _ -> {:error, :unavailable}
  end

  @doc """
  Read a launch of this principal. Another user's token looks like an unknown
  one. The policy applies again, because it can change during a launch.
  """
  @spec status(term(), Mesh.Principal.t(), keyword()) ::
          {:ok, %{zone: String.t(), name: String.t(), status: status()}}
          | {:error, :not_found | :forbidden}
  def status(token, principal, opts) do
    with {:ok, entry} <- fetch(token, opts),
         true <- {entry.tenant_id, entry.actor_id} == {principal.tenant_id, principal.actor_id} do
      if entry.zone in zones(principal, opts),
        do: {:ok, Map.take(entry, [:zone, :name, :status])},
        else: {:error, :forbidden}
    else
      _ -> {:error, :not_found}
    end
  end

  defp fetch(token, opts) do
    with <<owner::binary-size(43), ".", _::binary-size(43)>> <- token,
         pid when is_pid(pid) <- GenServer.call(server(opts), {:owner, owner}) do
      GenServer.call(pid, {:status, token})
    else
      _ -> {:error, :not_found}
    end
  catch
    :exit, _ -> {:error, :not_found}
  end

  defp alias?(principal, zone, name, ingress, opts) do
    named = ingress.named_routes

    named.enabled and Hostname.valid_alias?(name, Hostname.reserved_aliases(ingress)) and
      (zone in named.claim_zones or Policy.tenant_admin?(principal, principal.tenant_id, opts))
  end

  defp provision(entry, target) do
    actor = entry.zone <> "/" <> entry.name

    with {:ok, %{actor_uid: uid} = binding} when is_binary(uid) <-
           Provisioner.ensure_actor(entry.tenant_id, actor, entry.zone, target.provisioner),
         {:ok, host} <- Hostname.format_host(target.shard, hex_id(uid), target.domain) do
      case short_route(entry, binding, target) do
        %{hostname: short, route_id: id} -> {:ok, %{host: short, uid: uid, route_id: id}}
        nil -> {:ok, %{host: host, uid: uid, route_id: hex_id(uid)}}
      end
    else
      {:error, reason} when is_atom(reason) -> {:error, reason}
      _ -> {:error, :unavailable}
    end
  catch
    :exit, _ -> {:error, :unavailable}
  end

  # A short name is a convenience. Any failure leaves the hex host.
  defp short_route(entry, binding, target) do
    (target.alias && alias_route(entry, binding, target)) ||
      (target.words && word_route(entry, binding.actor_uid, target)) || nil
  catch
    :exit, _ -> nil
  end

  defp alias_route(%{zone: zone, name: name} = entry, %{actor_uid: uid} = binding, target) do
    case RouteSync.lookup_route(name, target.routes) do
      {:ok, %{route_kind: :named, owner_actor_uid: ^uid, owner_zone: ^zone} = live} ->
        reuse(live, Map.get(binding, :activation_id), target)

      {:error, :not_found} ->
        # An expired alias that did not come back has a grant in the store. A
        # claim would replace the audience that an admin gave it.
        with {:error, :not_found} <- RouteSync.named_route(name, target.routes),
             %{} = grant <- grant(entry, uid, target),
             grant = Map.put(grant, :route_id, name),
             {:ok, route} <- RouteSync.put_named_route(grant, target.routes) do
          route
        else
          _ -> nil
        end

      _ ->
        nil
    end
  end

  # A write raises the epoch and cuts the open streams, and it could widen an
  # audience that an admin narrowed. So change only a selector that the actor
  # published before it resumed and that nobody resolved: it names an old run.
  defp reuse(live, activation, target) do
    if live.endpoint_name && is_nil(live.runtime_ref) && is_nil(live.endpoint_verified_at_ms) &&
         is_binary(activation) && live.activation_id != activation do
      expected = [expected_rebind_generation: live.rebind_generation]
      grant = live |> Map.put(:route_epoch, live.route_epoch + 1) |> Map.put(:activation_id, activation)

      case RouteSync.put_named_route(grant, expected ++ target.routes) do
        {:ok, route} -> route
        _ -> nil
      end
    else
      live
    end
  end

  defp word_route(entry, uid, target) do
    if grant = grant(entry, uid, target) do
      RouteSync.recover_routes(entry.tenant_id, {:owner, uid}, target.routes)
      same = [:tenant_id, :owner_actor_id, :owner_actor_uid, :owner_zone] ++ @target ++ @audience

      # The actor can expose other endpoints on word IDs of its own.
      Enum.find(RouteSync.list_routes(target.routes), fn route ->
        Hostname.word_route_id?(route.route_id, target.shard) and
          route.route_kind == :ephemeral and
          Enum.all?(same, &(route[&1] == grant[&1]))
      end) || mint(grant, same, target, @mint_attempts)
    end
  end

  # Another writer can take the ID or mint a matching word route first. The
  # route table and shared store serialize both decisions.
  defp mint(grant, same, target, attempts) do
    id =
      Hostname.mint_route_id(:words,
        shard: target.shard,
        taken?: &RouteSync.route_id_taken?(&1, target.routes),
        reserved_aliases: target.reserved
      )

    route = Map.merge(grant, %{route_id: id, shard: target.shard})

    case RouteSync.ensure_word_route(route, same, target.routes) do
      {:ok, route} -> route
      {:error, :route_id_reused} when attempts > 1 -> mint(grant, same, target, attempts - 1)
      _ -> nil
    end
  end

  # The hex route has the verified zone, audience and endpoint of the actor. An
  # unknown, denied or foreign one gives no short name, and authorize_app/4 then
  # decides on the hex route itself.
  defp grant(%{tenant_id: tenant, zone: zone} = entry, uid, target) do
    case RouteSync.lookup_route(hex_id(uid), target.routes) do
      {:ok, %{tenant_id: ^tenant, owner_actor_uid: ^uid, owner_zone: ^zone} = route} ->
        route
        |> Map.take(@grant)
        |> Map.merge(%{tenant_id: tenant, owner_actor_id: zone <> "/" <> entry.name})

      _ ->
        nil
    end
  end

  defp random, do: Base.url_encode64(:crypto.strong_rand_bytes(32), padding: false)
  defp now, do: System.monotonic_time(:millisecond)

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    limits = opts[:config].limits
    owner = random()
    pg = opts[:pg] || :mesh_pg
    group = {__MODULE__, opts[:auth_host], opts[:mesh_issuer]}
    if Process.whereis(pg), do: :ok = :pg.join(pg, {group, owner}, self())
    ttl = opts[:launch_ttl_ms] || max(limits.cold_wake_timeout_ms + 60_000, 120_000)
    sweep = min(ttl, @sweep)
    Process.send_after(self(), :sweep, sweep)

    {:ok,
     %{
       table: :ets.new(__MODULE__, [:private]),
       owner: owner,
       group: group,
       pg: pg,
       max: limits.wake_bulkhead_max,
       max_per_principal: opts[:max_launches_per_principal] || 4,
       max_entries: opts[:max_launch_entries] || 1_024,
       ttl: ttl,
       sweep: sweep,
       jobs: %{}
     }}
  end

  @impl true
  def handle_call({:owner, owner}, _, %{owner: owner} = state), do: {:reply, self(), state}

  def handle_call({:owner, owner}, _, state) do
    case Process.whereis(state.pg) && :pg.get_members(state.pg, {state.group, owner}) do
      [pid] -> {:reply, pid, state}
      _ -> {:reply, nil, state}
    end
  end

  def handle_call({:status, token}, _, state) do
    result =
      case :ets.lookup(state.table, token) do
        [{_, deadline, entry}] -> if deadline > now(), do: {:ok, entry}, else: {:error, :not_found}
        [] -> {:error, :not_found}
      end

    {:reply, result, state}
  end

  def handle_call({:capacity, principal}, _, state),
    do: {:reply, capacity(state, principal), state}

  def handle_call({:launch, entry, target, wait}, from, state) do
    principal = {entry.tenant_id, entry.actor_id}

    case capacity(state, principal) do
      :ok -> {:noreply, start_job(state, principal, entry, target, wait, from)}
      error -> {:reply, error, state}
    end
  end

  defp capacity(state, principal) do
    if map_size(state.jobs) < state.max and
         Enum.count(state.jobs, fn {_, job} -> job.principal == principal end) <
           state.max_per_principal and entry_free?(state),
       do: :ok,
       else: {:error, :overloaded}
  end

  # An ended launch keeps its entry for the status page, so entries have their
  # own limit.
  defp entry_free?(state) do
    :ets.info(state.table, :size) < state.max_entries or
      (purge(state.table) > 0 and :ets.info(state.table, :size) < state.max_entries)
  end

  defp purge(table),
    do: :ets.select_delete(table, [{{:_, :"$1", :_}, [{:"=<", :"$1", now()}], [true]}])

  defp start_job(state, principal, entry, target, wait, from) do
    token = state.owner <> "." <> random()
    :ets.insert(state.table, {token, now() + state.ttl, entry})
    # The link ends the task with this process.
    task = Task.async(fn -> provision(entry, target) end)
    timer = Process.send_after(self(), {:detach, task.ref}, wait)
    job = %{task: task, token: token, from: from, timer: timer, principal: principal}
    put_in(state.jobs[task.ref], job)
  end

  @impl true
  def handle_info({:detach, ref}, state) do
    case state.jobs[ref] do
      %{from: from, token: token} when not is_nil(from) ->
        GenServer.reply(from, {:pending, token})
        {:noreply, put_in(state.jobs[ref].from, nil)}

      _ ->
        {:noreply, state}
    end
  end

  def handle_info(:sweep, state) do
    Process.send_after(self(), :sweep, state.sweep)
    purge(state.table)

    # A launch whose token expired must not hold a slot.
    {jobs, expired} = Map.split_with(state.jobs, fn {_, job} -> :ets.member(state.table, job.token) end)

    for {_, job} <- expired do
      Task.shutdown(job.task, :brutal_kill)
      reply(job, {:error, :timeout})
    end

    {:noreply, %{state | jobs: jobs}}
  end

  def handle_info({:DOWN, ref, :process, _, _}, state),
    do: finish(state, ref, {:error, :unavailable})

  def handle_info({ref, result}, state) when is_reference(ref) do
    Process.demonitor(ref, [:flush])
    finish(state, ref, result)
  end

  def handle_info({:EXIT, _, _}, state), do: {:noreply, state}

  defp finish(state, ref, result) do
    case Map.pop(state.jobs, ref) do
      {nil, _} ->
        {:noreply, state}

      {%{from: nil} = job, jobs} ->
        case :ets.lookup(state.table, job.token) do
          [{token, deadline, entry}] ->
            :ets.insert(state.table, {token, deadline, %{entry | status: result}})

          [] ->
            :ok
        end

        {:noreply, %{state | jobs: jobs}}

      {job, jobs} ->
        # The caller never saw the token.
        :ets.delete(state.table, job.token)
        reply(job, result)
        {:noreply, %{state | jobs: jobs}}
    end
  end

  defp reply(%{from: nil}, _), do: :ok

  defp reply(job, result) do
    Process.cancel_timer(job.timer)
    GenServer.reply(job.from, result)
  end
end
