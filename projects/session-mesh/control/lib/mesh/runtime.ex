defmodule Mesh.Runtime do
  @moduledoc "Runtime boundary. Credentials always go to VerifyCaller before use."
  alias Mesh.{Adapter, Principal}

  @type result :: {:ok, map()} | {:error, atom()}
  @callback verify_caller(binary(), keyword()) :: {:ok, Principal.t()} | {:error, atom()}
  @callback verify_caller_with_epoch(binary(), keyword()) ::
              {:ok, Principal.t(), non_neg_integer() | nil} | {:error, atom()}
  @optional_callbacks verify_caller_with_epoch: 2
  @callback resolve_endpoint(binary(), binary(), keyword()) :: result()
  @callback lookup_route(binary(), binary(), keyword()) :: result()
  @callback wake(binary(), binary(), binary(), keyword()) :: result()

  def adapter(opts) do
    Keyword.get_lazy(opts, :runtime, fn ->
      config = Keyword.fetch!(opts, :config)

      case config.adapters.runtime do
        %{transport: :stub} ->
          {Adapter.Stub, [server: opts[:stub] || Adapter.Stub]}

        %{transport: :grpc, endpoint: endpoint} ->
          {Adapter.GRPC,
           [
             endpoint: endpoint,
             allow_insecure_local: config.wedges.ingress.local_dev_only,
             pool: opts[:runtime_pool] || Adapter.GRPC.Pool
           ]}
      end
    end)
  end

  def verify_caller(credential, opts) do
    with {:ok, principal, _} <- verify_caller_with_epoch(credential, opts), do: {:ok, principal}
  end

  @spec verify_caller_with_epoch(binary(), keyword()) ::
          {:ok, Principal.t(), non_neg_integer() | nil} | {:error, atom()}
  def verify_caller_with_epoch(credential, opts)
      when is_binary(credential) and credential != "" do
    {module, runtime_opts} = adapter(opts)

    result =
      if Code.ensure_loaded?(module) and function_exported?(module, :verify_caller_with_epoch, 2) do
        module.verify_caller_with_epoch(credential, runtime_opts)
      else
        with {:ok, principal} <- module.verify_caller(credential, runtime_opts),
             do: {:ok, principal, nil}
      end

    with {:ok, %Principal{} = principal, epoch}
         when is_nil(epoch) or (is_integer(epoch) and epoch >= 0) <- result,
         false <- Principal.expired?(principal) do
      {:ok, principal, epoch}
    else
      {:error, reason} when reason in [:unavailable, :timeout] -> {:error, :unavailable}
      _ -> {:error, :unauthorized}
    end
  end

  def verify_caller_with_epoch(_, _), do: {:error, :unauthorized}
end

defmodule Mesh.Runtime.Wakes do
  @moduledoc "Shares in-flight wakes and a failure circuit across one runtime adapter."
  use GenServer

  def start_link(opts),
    do: GenServer.start_link(__MODULE__, opts, name: opts[:wakes] || __MODULE__)

  # Reserve before the session commits a delivery. A fresh local session must
  # also respect this actor's previous admissions across activation changes.
  def reserve(opts, {tenant, uid, _}, zone, history) do
    limit = Mesh.Config.wake_limits(opts[:config], zone).wakes_per_hour
    GenServer.call(opts[:wakes] || __MODULE__, {:reserve, {tenant, uid}, limit, history})
  catch
    :exit, _ -> {:error, :unavailable}
  end

  def request_reserved(opts, key, generation) do
    server = opts[:wakes] || __MODULE__
    ref = Process.monitor(server)
    GenServer.cast(server, {:wake, key, {self(), generation, ref}})
    ref
  end

  @impl true
  def init(opts) do
    {:ok,
     %{
       adapter: Mesh.Runtime.adapter(opts),
       tasks: opts[:wake_tasks] || Mesh.WakeTasks,
       limits: opts[:config].limits,
       metrics_table: opts[:metrics_table],
       jobs: %{},
       admissions: %{},
       failures: 0,
       cooldown: nil,
       retry_at: nil
     }}
  end

  @impl true
  def handle_call({:reserve, actor, limit, history}, _, state) do
    now = System.system_time(:millisecond)
    previous = Map.get(state.admissions, actor, [])

    recent =
      (previous ++ history)
      |> Enum.uniq()
      |> Enum.filter(fn {at, _} -> at > now - 3_600_000 end)

    if length(recent) >= limit do
      {:reply, {:error, :overloaded}, state}
    else
      entry = {now, :crypto.strong_rand_bytes(12)}
      Process.send_after(self(), {:forget, actor, entry}, 3_600_000)
      {:reply, {:ok, [entry | recent]}, put_in(state.admissions[actor], [entry | previous])}
    end
  end

  @impl true
  def handle_cast({:wake, key, waiter}, state) do
    cond do
      job = state.jobs[key] ->
        {:noreply, put_in(state.jobs[key].waiters, [waiter | job.waiters])}

      state.retry_at && System.monotonic_time(:millisecond) < state.retry_at ->
        emit_wake(:circuit_open, 1, state.metrics_table)
        notify(waiter, {:error, :circuit_open})
        {:noreply, state}

      map_size(state.jobs) >= state.limits.wake_bulkhead_max ->
        emit_wake(:overloaded, 0, state.metrics_table)
        notify(waiter, {:error, :overloaded})
        {:noreply, state}

      true ->
        {:noreply, start_wake(state, key, waiter)}
    end
  end

  defp start_wake(state, {tenant, uid, activation} = key, waiter) do
    {adapter, opts} = state.adapter
    timeout = state.limits.wake_timeout_ms

    task =
      Task.Supervisor.async_nolink(state.tasks, fn ->
        opts = Keyword.put(opts, :timeout, timeout)

        # A missing activation does not imply that the actor was deleted.
        # Keep both RPCs under the same timeout and bulkhead.
        case adapter.wake(tenant, uid, activation, opts) do
          {:error, :not_found} ->
            {:resolved, adapter.resolve_endpoint(tenant, uid, Keyword.delete(opts, :activation_id))}

          result ->
            result
        end
      end)

    timer = Process.send_after(self(), {:timeout, task.ref}, timeout)
    put_in(state.jobs[key], %{task: task, timer: timer, waiters: [waiter]})
  end

  @impl true
  def handle_info({:forget, actor, entry}, state) do
    case List.delete(state.admissions[actor], entry) do
      [] -> {:noreply, %{state | admissions: Map.delete(state.admissions, actor)}}
      entries -> {:noreply, put_in(state.admissions[actor], entries)}
    end
  end

  def handle_info({:timeout, ref}, state), do: finish(ref, {:error, :timeout}, state)

  def handle_info({:DOWN, ref, :process, _, _}, state),
    do: finish(ref, {:error, :unavailable}, state)

  def handle_info({ref, result}, state) when is_reference(ref), do: finish(ref, result, state)

  def handle_info({:cooldown, token}, %{cooldown: token} = state) do
    Mesh.Metrics.set_gauge(:session_mesh_wake_circuit_open, 0, %{},
      metrics_table: state.metrics_table
    )

    {:noreply, %{state | retry_at: nil, cooldown: nil, failures: 0}}
  end

  def handle_info({:cooldown, _}, state), do: {:noreply, state}

  defp finish(ref, result, state) do
    case Enum.find(state.jobs, fn {_, job} -> job.task.ref == ref end) do
      nil ->
        {:noreply, state}

      {key, job} ->
        Process.cancel_timer(job.timer)
        Task.shutdown(job.task, :brutal_kill)
        Enum.each(job.waiters, &notify(&1, result))
        failures = if match?({:ok, _}, result), do: 0, else: state.failures + 1

        retry_at =
          if failures >= state.limits.wake_breaker_threshold,
            do: System.monotonic_time(:millisecond) + state.limits.wake_breaker_cooldown_ms

        cooldown =
          if retry_at do
            token = make_ref()
            Process.send_after(self(), {:cooldown, token}, state.limits.wake_breaker_cooldown_ms)
            token
          end

        outcome =
          case result do
            {:ok, _} -> :ok
            {:resolved, {:error, reason}} -> reason
            {:resolved, {:ok, _}} -> :not_found
            {:error, reason} -> reason
            _ -> :error
          end

        emit_wake(outcome, if(retry_at, do: 1, else: 0), state.metrics_table)

        {:noreply,
         %{
           state
           | jobs: Map.delete(state.jobs, key),
             failures: failures,
             retry_at: retry_at,
             cooldown: cooldown
         }}
    end
  end

  defp emit_wake(result, circuit_open, metrics_table) do
    :telemetry.execute([:mesh, :wake, :call], %{count: 1, circuit_open: circuit_open}, %{
      result: result,
      metrics_table: metrics_table
    })
  end

  defp notify({pid, generation, ref}, result), do: send(pid, {:wake, generation, ref, result})
end
