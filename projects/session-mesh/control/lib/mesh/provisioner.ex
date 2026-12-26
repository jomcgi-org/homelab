defmodule Mesh.Provisioner do
  @moduledoc """
  Coordinates one runtime adapter. Concurrent wakes share one job and a
  successful binding of an actor UID remains current until suspension. A
  qualified `<zone>/<name>` asks the adapter each time.

  Dispatch keys must include the tenant and request scope. The handoff ledger
  lasts for the life of this process. An interrupted handoff stays claimed.
  """
  use GenServer

  @type binding :: %{actor_uid: String.t(), activation_id: String.t(), runtime_ref: String.t()}
  @callback ensure_actor(
              tenant_id :: String.t(),
              actor_uid :: String.t(),
              zone :: String.t(),
              opts :: keyword()
            ) :: {:ok, map()} | {:error, atom()}
  @callback suspend(
              tenant_id :: String.t(),
              actor_uid :: String.t(),
              activation_id :: String.t(),
              opts :: keyword()
            ) :: {:ok, map()} | {:error, atom()}

  def start_link(opts \\ []),
    do: GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))

  defp server(opts), do: opts[:provisioner] || opts[:server] || __MODULE__

  @spec ensure_actor(String.t(), String.t(), String.t(), keyword()) ::
          {:ok, binding()} | {:error, atom()}
  def ensure_actor(tenant, uid, zone, opts \\ []),
    do: GenServer.call(server(opts), {:ensure, {tenant, uid}, zone, opts[:request_id]}, :infinity)

  @spec suspend(String.t(), String.t(), String.t(), keyword()) :: {:ok, map()} | {:error, atom()}
  def suspend(tenant, uid, activation, opts \\ []),
    do: GenServer.call(server(opts), {:suspend, {tenant, uid}, activation}, :infinity)

  @spec dispatch_once(term(), term(), (-> term()), keyword()) :: {:ok, term()} | {:error, term()}
  def dispatch_once(key, hash, fun, opts \\ []) do
    # Run upstream I/O in the request process only after the claim is visible.
    case GenServer.call(server(opts), {:claim, key, hash}) do
      {:claimed, owner} ->
        result =
          case fun.() do
            {:ok, _} = ok -> ok
            {:error, _} = error -> error
            value -> {:ok, value}
          end

        GenServer.call(owner, {:complete, key, hash, result})

      result ->
        result
    end
  end

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)

    {:ok,
     %{
       adapter: opts[:adapter] || Mesh.Adapter.ProvisionerGRPC,
       opts: opts[:adapter_opts] || [],
       max: opts[:wake_bulkhead_max] || 64,
       timeout: opts[:cold_wake_timeout_ms] || 90_000,
       jobs: %{},
       active: %{},
       ledger: %{}
     }}
  end

  @impl true
  def handle_call({:ensure, key, zone, id}, from, state) do
    case state.jobs[key] do
      %{op: :ensure, waiters: waiters} ->
        {:noreply, put_in(state.jobs[key].waiters, [from | waiters])}

      nil ->
        cond do
          binding = state.active[key] ->
            {:reply, {:ok, binding}, state}

          map_size(state.jobs) >= state.max ->
            {:reply, {:error, :overloaded}, state}

          true ->
            # The adapter's own default deadline can be shorter than a cold wake.
            opts = Keyword.put_new(state.opts, :timeout, state.timeout)
            opts = if id, do: Keyword.put(opts, :request_id, id), else: opts
            start_job(state, key, :ensure, zone, opts, from)
        end

      _ ->
        {:reply, {:error, :overloaded}, state}
    end
  end

  def handle_call({:suspend, key, activation}, from, state) do
    cond do
      state.jobs[key] ->
        {:reply, {:error, :overloaded}, state}

      state.active[key] && state.active[key].activation_id != activation ->
        {:reply, {:error, :not_found}, state}

      true ->
        start_job(state, key, :suspend, activation, state.opts, from)
    end
  end

  def handle_call({:claim, key, hash}, _, state) do
    case state.ledger[key] do
      nil ->
        {:reply, {:claimed, self()},
         put_in(state.ledger[key], {hash, {:error, :already_handed_off}})}

      {^hash, result} ->
        {:reply, result, state}

      _ ->
        {:reply, {:error, :conflict}, state}
    end
  end

  def handle_call({:complete, key, hash, result}, _, state),
    do: {:reply, result, put_in(state.ledger[key], {hash, result})}

  defp start_job(state, {tenant, uid} = key, op, arg, opts, from) do
    adapter = state.adapter

    task =
      Task.async(fn ->
        case op do
          :ensure -> adapter.ensure_actor(tenant, uid, arg, opts)
          :suspend -> adapter.suspend(tenant, uid, arg, opts)
        end
      end)

    timer = Process.send_after(self(), {:timeout, task.ref}, state.timeout)
    job = %{task: task, timer: timer, op: op, waiters: [from]}
    {:noreply, put_in(state.jobs[key], job)}
  end

  @impl true
  def handle_info({:timeout, ref}, state), do: finish(state, ref, {:error, :timeout})

  def handle_info({:DOWN, ref, :process, _, _}, state),
    do: finish(state, ref, {:error, :unavailable})

  def handle_info({:EXIT, _, _}, state), do: {:noreply, state}
  def handle_info({ref, result}, state) when is_reference(ref), do: finish(state, ref, result)

  defp finish(state, ref, result) do
    case Enum.find(state.jobs, fn {_, job} -> job.task.ref == ref end) do
      nil ->
        {:noreply, state}

      {key, job} ->
        Process.cancel_timer(job.timer)
        Task.shutdown(job.task, :brutal_kill)

        {_, uid} = key

        active =
          case {job.op, result} do
            # suspend/4 names an actor by its UID, so it could never remove the
            # binding of a qualified <zone>/<name>.
            {:ensure, {:ok, %{actor_uid: ^uid} = binding}} -> Map.put(state.active, key, binding)
            # Even a lost Suspend response may mean the actor has stopped.
            {:suspend, _} -> Map.delete(state.active, key)
            _ -> state.active
          end

        Enum.each(job.waiters, &GenServer.reply(&1, result))
        {:noreply, %{state | active: active, jobs: Map.delete(state.jobs, key)}}
    end
  end
end
