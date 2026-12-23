defmodule Mesh.Adapter.ProvisionerStub do
  @moduledoc "In-memory provisioner. Each successful restore advances the activation counter."
  use GenServer
  @behaviour Mesh.Provisioner

  def start_link(opts \\ []),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  def ensure_count(server, key), do: GenServer.call(server, {:count, key, :ensure_calls})
  def suspend_count(server, key), do: GenServer.call(server, {:count, key, :suspend_calls})
  def set_actor(server, {_, _} = key, attrs), do: GenServer.call(server, {:set, key, attrs})

  @impl true
  def ensure_actor(tenant, uid, _zone, opts) do
    {delay, binding} = GenServer.call(opts[:server] || __MODULE__, {:ensure, {tenant, uid}})
    # Sleep outside the server so independent actors can wake in parallel.
    Process.sleep(opts[:delay_ms] || delay)
    {:ok, binding}
  end

  @impl true
  def suspend(tenant, uid, activation, opts),
    do: GenServer.call(opts[:server] || __MODULE__, {:suspend, {tenant, uid}, activation})

  @impl true
  def init(opts), do: {:ok, %{actors: :ets.new(:actors, [:private]), delay: opts[:delay_ms] || 0}}

  defp actor(state, key) do
    :ets.lookup_element(state.actors, key, 2, %{
      activation_id: nil,
      runtime_ref: "local",
      suspended: true,
      incarnation: 0,
      ensure_calls: 0,
      suspend_calls: 0
    })
  end

  @impl true
  def handle_call({:count, key, field}, _, state) do
    count =
      case key do
        {_, _} -> actor(state, key)[field]
        uid -> Enum.sum(for [a] <- :ets.match(state.actors, {{:_, uid}, :"$1"}), do: a[field])
      end

    {:reply, count, state}
  end

  def handle_call({:set, key, attrs}, _, state) do
    actor = Map.merge(actor(state, key), Map.new(attrs))

    actor =
      case actor.activation_id do
        "act-" <> suffix ->
          case Integer.parse(suffix) do
            {n, ""} -> %{actor | incarnation: max(n, actor.incarnation)}
            _ -> actor
          end

        _ ->
          actor
      end

    :ets.insert(state.actors, {key, actor})
    {:reply, :ok, state}
  end

  def handle_call({:ensure, {_, uid} = key}, _, state) do
    actor = actor(state, key)

    actor =
      if actor.suspended or is_nil(actor.activation_id) do
        n = actor.incarnation + 1
        %{actor | activation_id: "act-#{n}", incarnation: n, suspended: false}
      else
        actor
      end

    :ets.insert(state.actors, {key, %{actor | ensure_calls: actor.ensure_calls + 1}})

    binding = %{
      actor_uid: uid,
      activation_id: actor.activation_id,
      runtime_ref: actor.runtime_ref
    }

    {:reply, {state.delay, binding}, state}
  end

  def handle_call({:suspend, key, activation}, _, state) do
    actor = actor(state, key)
    valid = not actor.suspended and actor.activation_id == activation
    actor = %{actor | suspend_calls: actor.suspend_calls + 1, suspended: valid or actor.suspended}
    :ets.insert(state.actors, {key, actor})
    {:reply, if(valid, do: {:ok, %{}}, else: {:error, :not_found}), state}
  end
end
