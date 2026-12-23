defmodule Mesh.ServicePool do
  @moduledoc """
  Dispatches asks to attached, attested specialists. Only slot admission and
  release are serialized. Discovery and delivery stay in the caller process.
  Accepted replies release their ask immediately. Unanswered asks expire.
  """
  use GenServer
  alias Mesh.{Config, Policy, Principal, Session, SessionSup}

  def start_link(opts \\ []),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  defp server(opts), do: opts[:service_pool] || opts[:server] || __MODULE__

  @spec call_service(Principal.t(), String.t(), term(), keyword()) ::
          {:ok, %{ask_id: String.t(), worker_actor_id: String.t()}} | {:error, atom()}
  def call_service(caller, service, payload, opts \\ []) do
    server = server(opts)
    defaults = GenServer.call(server, :options)
    opts = Keyword.merge(defaults, Keyword.delete(opts, :server))
    opts = Keyword.put(opts, :topic, %{kind: "service", key: service})
    timeout = opts[:timeout_s] || 60
    # A reply may be accepted by an origin session on another node.
    ask_id = defaults[:pool_id] <> "." <> random_id()
    ask = {caller.tenant_id, ask_id}

    with {:ok, owner} <- SessionSup.owner(caller, opts),
         workers = eligible(caller, service, opts),
         {:ok, worker, slot} <- GenServer.call(server, {:reserve, workers, timeout, ask}) do
      case Session.ask(owner, caller, worker, payload, Keyword.put(opts, :ask_id, ask_id)) do
        {:ok, %{ask_id: ^ask_id}} ->
          {:ok, %{ask_id: ask_id, worker_actor_id: worker}}

        error ->
          GenServer.call(server, {:cancel, slot})
          error
      end
    end
  end

  @doc "Release only the specified {tenant_id, ask_id} or reservation reference."
  def release(ask, opts \\ []) when is_reference(ask) or tuple_size(ask) == 2,
    do: GenServer.call(server(opts), {:release, ask})

  defp random_id, do: Base.url_encode64(:crypto.strong_rand_bytes(16), padding: false)

  @doc false
  def accepted(_, _, %{tenant_id: tenant, ask_id: id}, {pool, pg, local}) do
    case id do
      <<owner::binary-size(22), ".", _::binary-size(22)>> ->
        targets = if owner == local, do: [pool], else: :pg.get_members(pg, {__MODULE__, owner})
        for pid <- targets, do: send(pid, {:accepted, {tenant, id}})

      _ ->
        :ok
    end
  end

  defp eligible(caller, service, opts) do
    group = {:topic, caller.tenant_id, "service", service}

    for pid <- :pg.get_members(opts[:pg], group),
        {:ok, %{state: :attached, principal: principal, topics: topics}} <- [Session.info(pid)],
        not Principal.expired?(principal),
        Enum.any?(topics, &match?(%{kind: "service", key: ^service, source: :attested}, &1)),
        Policy.authorize(caller, principal, :discover, opts) == :allow,
        Policy.authorize(caller, principal, :ask, opts) == :allow,
        {:ok, ^pid} <- [SessionSup.lookup({:actor, caller.tenant_id, principal.actor_id}, opts)],
        do: {caller.tenant_id, principal.actor_id}
  end

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    handler = {__MODULE__, opts[:name] || self()}
    pg = opts[:pg] || :mesh_pg
    pool_id = random_id()
    if Process.whereis(pg), do: :ok = :pg.join(pg, {__MODULE__, pool_id}, self())
    :telemetry.detach(handler)

    :ok =
      :telemetry.attach(
        handler,
        [:mesh, :session, :reply_accepted],
        &__MODULE__.accepted/4,
        {self(), pg, pool_id}
      )

    defaults = [
      pg: pg,
      pool_id: pool_id,
      config: opts[:config] || Config.default(),
      table: opts[:policy_table] || opts[:table] || :mesh_policy_store,
      keys_server: opts[:keys_server] || Mesh.Keys
    ]

    {:ok,
     %{
       opts: defaults,
       handler: handler,
       asks: %{},
       counts: :ets.new(:loads, [:private]),
       slots: %{},
       max: opts[:max_inflight_per_worker] || 8,
       sequence: 0
     }}
  end

  @impl true
  def terminate(_, state), do: :telemetry.detach(state.handler)

  @impl true
  def handle_call(:options, _, state), do: {:reply, state.opts, state}
  def handle_call({:reserve, [], _, _}, _, state), do: {:reply, {:error, :not_found}, state}

  def handle_call({:reserve, workers, timeout, ask}, _, state) do
    # The oldest assignment wins a load tie, independent of :pg enumeration order.
    {count, _, {_, worker} = key} =
      Enum.min(
        for key <- workers do
          {n, last} = :ets.lookup_element(state.counts, key, 2, {0, 0})
          {n, last, key}
        end
      )

    if count >= state.max do
      {:reply, {:error, :overloaded}, state}
    else
      seq = state.sequence + 1
      :ets.insert(state.counts, {key, {count + 1, seq}})
      ref = :erlang.start_timer(timeout * 1000, self(), :expire)

      state = %{
        state
        | slots: Map.put(state.slots, ref, {key, ask}),
          asks: Map.put(state.asks, ask, ref),
          sequence: seq
      }

      {:reply, {:ok, worker, ref}, state}
    end
  end

  def handle_call({:cancel, ref}, _, state), do: {:reply, :ok, free(state, ref)}

  def handle_call({:release, ask}, _, state) do
    ref = if is_reference(ask), do: ask, else: state.asks[ask]
    {:reply, :ok, free(state, ref)}
  end

  @impl true
  def handle_info({:accepted, ask}, state), do: {:noreply, free(state, state.asks[ask])}
  def handle_info({:timeout, ref, :expire}, state), do: {:noreply, free(state, ref)}

  defp free(state, ref) do
    case Map.pop(state.slots, ref) do
      {nil, _} ->
        state

      {{key, ask}, slots} ->
        Process.cancel_timer(ref)
        {count, last} = :ets.lookup_element(state.counts, key, 2)
        :ets.insert(state.counts, {key, {count - 1, last}})
        %{state | slots: slots, asks: Map.delete(state.asks, ask)}
    end
  end
end
