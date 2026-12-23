defmodule Mesh.ServicePool do
  @moduledoc """
  Dispatches asks to attached, attested specialists. Only slot admission and
  release are serialized. Discovery and delivery stay in the caller process.
  Call release/2 on completion. Unreleased slots expire with the ask.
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

    with {:ok, owner} <- SessionSup.owner(caller, opts),
         workers = eligible(caller, service, opts),
         {:ok, worker, slot} <- GenServer.call(server, {:reserve, workers, timeout}) do
      case Session.ask(owner, caller, worker, payload, opts) do
        {:ok, %{ask_id: ask_id}} ->
          {:ok, %{ask_id: ask_id, worker_actor_id: worker}}

        error ->
          GenServer.call(server, {:cancel, slot})
          error
      end
    end
  end

  @doc "Pass tenant_id when the same worker name is active in multiple tenants."
  def release(worker, opts \\ []),
    do: GenServer.call(server(opts), {:release, opts[:tenant_id], worker})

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
    defaults = [
      pg: opts[:pg] || :mesh_pg,
      config: opts[:config] || Config.default(),
      table: opts[:policy_table] || opts[:table] || :mesh_policy_store,
      keys_server: opts[:keys_server] || Mesh.Keys
    ]

    {:ok,
     %{
       opts: defaults,
       counts: :ets.new(:loads, [:private]),
       slots: %{},
       max: opts[:max_inflight_per_worker] || 8,
       sequence: 0
     }}
  end

  @impl true
  def handle_call(:options, _, state), do: {:reply, state.opts, state}
  def handle_call({:reserve, [], _}, _, state), do: {:reply, {:error, :not_found}, state}

  def handle_call({:reserve, workers, timeout}, _, state) do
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
      state = %{state | slots: Map.put(state.slots, ref, {key, seq}), sequence: seq}
      {:reply, {:ok, worker, ref}, state}
    end
  end

  def handle_call({:cancel, ref}, _, state), do: {:reply, :ok, free(state, ref)}

  def handle_call({:release, tenant, worker}, _, state) do
    slots =
      for {ref, {{t, ^worker}, seq}} <- state.slots,
          tenant == nil or tenant == t,
          do: {seq, ref, t}

    case Enum.uniq_by(slots, &elem(&1, 2)) do
      [] ->
        {:reply, :ok, state}

      [_] ->
        {_, ref, _} = Enum.min(slots)
        {:reply, :ok, free(state, ref)}

      _ ->
        {:reply, {:error, :not_found}, state}
    end
  end

  @impl true
  def handle_info({:timeout, ref, :expire}, state), do: {:noreply, free(state, ref)}

  defp free(state, ref) do
    case Map.pop(state.slots, ref) do
      {nil, _} ->
        state

      {{key, _}, slots} ->
        Process.cancel_timer(ref)
        {count, last} = :ets.lookup_element(state.counts, key, 2)
        :ets.insert(state.counts, {key, {count - 1, last}})
        %{state | slots: slots}
    end
  end
end
