defmodule Mesh.Metrics do
  @moduledoc """
  Node-local Prometheus metrics. Request processes update ETS directly.
  Use :metrics_table in mesh options and telemetry metadata to select a tree.
  Standalone callers can pass :table to the metric helpers.
  """
  use GenServer
  alias Mesh.{Policy, RouteSync, SessionSup, StreamProxy}
  alias Mesh.Ingress.EnvoyControl

  @metrics %{
    session_mesh_sessions_active: {:gauge, [], "Sessions on this node."},
    session_mesh_mcp_requests_total: {:counter, [:tool, :status], "MCP requests by HTTP status."},
    session_mesh_policy_version: {:gauge, [], "Version of the active policy."},
    session_mesh_policy_reloads_total: {:counter, [:result], "Policy reload attempts."},
    session_mesh_audit_events_total: {:counter, [:action, :result], "Audit events by outcome."},
    session_mesh_ingress_requests_total:
      {:counter, [:mode, :status], "Ingress requests by HTTP status."},
    session_mesh_stream_proxy_active_streams: {:gauge, [], "Open proxy streams."},
    session_mesh_stream_proxy_revocations_total:
      {:counter, [:reason], "Proxy streams cut by revocation or lease expiry."},
    session_mesh_envoy_lease_valid:
      {:gauge, [], "One when Envoy has a lease. Absent without the Envoy module."},
    session_mesh_revocation_cut_ms: {:histogram, [], "Time to cut revoked streams in milliseconds."},
    session_mesh_idp_propagation_lag_ms:
      {:gauge, [], "Last identity provider propagation lag in milliseconds."},
    session_mesh_empty_wake_trips_total: {:counter, [], "Actors blocked after repeated empty wakes."},
    session_mesh_suspend_failures_total: {:counter, [], "Failed attempts to suspend a parked actor."},
    session_mesh_wake_calls_total: {:counter, [:result], "Runtime wake calls."},
    session_mesh_wake_circuit_open: {:gauge, [], "One when the wake circuit is open."},
    session_mesh_meter_reserve_total: {:counter, [:unit_kind, :result], "Meter reserve RPCs."},
    session_mesh_meter_settle_total: {:counter, [:result], "Meter settle RPCs."},
    session_mesh_meter_units_spent_total: {:counter, [:unit_kind], "Units spent on completed calls."},
    session_mesh_meter_charge_tokens_total:
      {:counter, [:result], "Charge tokens requested over HTTP."},
    session_mesh_meter_admissions_total:
      {:counter, [:result], "Provider calls that a service admitted over HTTP."},
    session_mesh_meter_settlements_total:
      {:counter, [:result], "Provider calls that a service settled over HTTP."},
    session_mesh_meter_overage_units_total:
      {:counter, [:unit_kind], "Units above the reservation of a settled call."},
    session_mesh_meter_overage_pending:
      {:gauge, [], "Charges above a reservation that the ledger has not taken yet."},
    session_mesh_rate_lease_decisions_total: {:counter, [:result], "Rate lease decisions."}
  }
  @buckets [10, 50, 100, 500, 1000, 5000, 15_000, 30_000]
  @histogram :session_mesh_revocation_cut_ms
  @empty_histogram List.to_tuple([@histogram, 0, 0 | List.duplicate(0, length(@buckets))])

  # Only values from this vocabulary can become labels. Never intern request data.
  @tools ~w(attach park detach mesh_inbox ack set_topics peers notify ask reply expose unexpose service_call)
  @values %{
    tool: @tools ++ ~w(initialize tools/list tools/call notifications/initialized unknown),
    # The Envoy module answers the requests of fast_path itself.
    mode: ~w(ext_authz proxy fast_path),
    action: @tools ++ ~w(policy_reload explain admin charge_token launch),
    reason: ~w(tenant route principal lease_expired revoked expired),
    result: ~w(ok error success failure allow deny allowed denied dropped unavailable timeout
               overloaded circuit_open rate_limited lease_expired unknown_quota invalid_demand
               stale_policy_version invalid_policy conflict insufficient_funds fenced
               not_found invalid_ack uncertain),
    unit_kind: ~w(customer_credits execution_budget provider_cash_exposure)
  }

  @events [
    [:mesh, :mcp, :request],
    [:mesh, :ingress, :request],
    [:mesh, :policy, :reload],
    [:mesh, :audit, :event],
    [:mesh, :stream_proxy, :revocation],
    [:mesh, :wake, :call],
    [:mesh, :rate_lease, :decision]
  ]

  def start_link(opts \\ []) do
    GenServer.start_link(__MODULE__, opts, name: Keyword.get(opts, :name, __MODULE__))
  end

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    table = :ets.new(table(opts), [:named_table, :public, :set, write_concurrency: true])
    # Expose a baseline before the first failed operation in each series.
    for action <- [:policy_reload, :explain, :admin] do
      inc(:session_mesh_audit_events_total, %{action: action, result: :unavailable}, 0, table: table)
    end

    for kind <- @values.unit_kind do
      inc(:session_mesh_meter_reserve_total, %{unit_kind: kind, result: :unavailable}, 0,
        table: table
      )
    end

    for metric <- [
          :session_mesh_meter_charge_tokens_total,
          :session_mesh_meter_admissions_total,
          :session_mesh_meter_settlements_total
        ] do
      inc(metric, %{result: :unavailable}, 0, table: table)
    end

    id = {__MODULE__, table}

    # A hard kill removes the table but can leave the global handler behind.
    :telemetry.detach(id)
    :ok = :telemetry.attach_many(id, @events, &__MODULE__.handle_event/4, table)
    {:ok, id}
  end

  @impl true
  def terminate(_, id), do: :telemetry.detach(id)

  defp table(opts), do: opts[:metrics_table] || opts[:table] || :mesh_metrics

  def request(kind, value, status, opts, count \\ 1) do
    key = if kind == :mcp, do: :tool, else: :mode
    metadata = %{key => label(key, value), status: status, metrics_table: opts[:metrics_table]}
    :telemetry.execute([:mesh, kind, :request], %{count: count}, metadata)
  end

  @doc false
  def handle_event(event, measurements, metadata, table) do
    if (metadata[:metrics_table] || :mesh_metrics) == table do
      record(event, measurements, metadata, table: table)
    end
  end

  defp record([:mesh, :mcp, :request], _, meta, opts),
    do: inc(:session_mesh_mcp_requests_total, meta, 1, opts)

  defp record([:mesh, :ingress, :request], data, meta, opts),
    do: inc(:session_mesh_ingress_requests_total, meta, data[:count] || 1, opts)

  defp record([:mesh, :policy, :reload], _, meta, opts),
    do: inc(:session_mesh_policy_reloads_total, meta, 1, opts)

  defp record([:mesh, :audit, :event], _, meta, opts),
    do: inc(:session_mesh_audit_events_total, meta, 1, opts)

  defp record([:mesh, :rate_lease, :decision], _, meta, opts),
    do: inc(:session_mesh_rate_lease_decisions_total, meta, 1, opts)

  defp record([:mesh, :wake, :call], data, meta, opts) do
    inc(:session_mesh_wake_calls_total, meta, 1, opts)
    set_gauge(:session_mesh_wake_circuit_open, data[:circuit_open], %{}, opts)
  end

  defp record([:mesh, :stream_proxy, :revocation], data, meta, opts) do
    # The Envoy module reports the time of a cut after its count.
    count = data[:count] || 1
    if count != 0, do: inc(:session_mesh_stream_proxy_revocations_total, meta, count, opts)
    observe_histogram(@histogram, data[:cut_ms], opts)
  end

  @spec inc(atom(), map(), non_neg_integer(), keyword()) :: :ok
  def inc(metric, labels \\ %{}, delta \\ 1, opts \\ []) do
    with {:counter, keys, _} <- @metrics[metric],
         true <- is_map(labels) and is_integer(delta) and delta >= 0 do
      values = for key <- keys, do: label(key, labels[key] || labels[Atom.to_string(key)])
      key = {metric, values}
      :ets.update_counter(table(opts), key, delta, {key, 0})
    end

    :ok
  rescue
    ArgumentError -> :ok
  end

  defp label(key, value) when is_atom(value) or is_integer(value),
    do: label(key, to_string(value))

  defp label(:result, value) when value in ["audit_unavailable", "ledger_unavailable"],
    do: "unavailable"

  defp label(:status, <<code, a, b>> = value)
       when code in ?1..?5 and a in ?0..?9 and b in ?0..?9,
       do: value

  defp label(key, value), do: if(value in Map.get(@values, key, []), do: value, else: "other")

  @spec set_gauge(atom(), number(), map(), keyword()) :: :ok
  def set_gauge(metric, value, _labels \\ %{}, opts \\ []) do
    if match?({:gauge, _, _}, @metrics[metric]) and is_number(value) do
      :ets.insert(table(opts), {metric, value})
    end

    :ok
  rescue
    ArgumentError -> :ok
  end

  @spec observe_histogram(atom(), number(), keyword()) :: :ok
  def observe_histogram(metric, value_ms, opts \\ []) do
    if metric == @histogram and is_number(value_ms) and value_ms >= 0 do
      # A single atomic update keeps cumulative buckets, count and sum consistent.
      buckets = for {limit, i} <- Enum.with_index(@buckets, 4), value_ms <= limit, do: {i, 1}
      updates = [{2, round(value_ms * 1000)}, {3, 1} | buckets]
      :ets.update_counter(table(opts), metric, updates, @empty_histogram)
    end

    :ok
  rescue
    ArgumentError -> :ok
  end

  @spec render(keyword()) :: String.t()
  def render(opts \\ []) do
    # First: this also collects the cuts that Envoy did not report yet.
    gauges = if live = opts[:live], do: live_gauges(live), else: %{}
    rows = snapshot(table(opts))

    @metrics
    |> Enum.sort()
    |> Enum.filter(fn {metric, _} ->
      metric != :session_mesh_envoy_lease_valid or is_map_key(gauges, metric)
    end)
    |> Enum.map_join(fn {metric, {type, keys, help}} ->
      header = "# HELP #{metric} #{help}\n# TYPE #{metric} #{type}\n"

      case type do
        :counter -> header <> counters(metric, keys, rows)
        :gauge -> header <> "#{metric} #{gauges[metric] || rows[metric] || 0}\n"
        :histogram -> header <> histogram(rows[metric] || @empty_histogram)
      end
    end)
  end

  defp snapshot(table) do
    Map.new(:ets.tab2list(table), fn
      {key, value} -> {key, value}
      row -> {elem(row, 0), row}
    end)
  rescue
    ArgumentError -> %{}
  end

  defp live_gauges(opts) do
    Map.merge(stream_gauges(EnvoyControl.enabled?(opts), opts), %{
      session_mesh_policy_version: read(fn -> Policy.version(opts) end),
      session_mesh_sessions_active: read(fn -> length(SessionSup.local_sessions(opts)) end),
      session_mesh_idp_propagation_lag_ms:
        read(fn -> RouteSync.idp_lag_ms(route_table: opts[:route_table] || :mesh_route_sync) end)
    })
  end

  defp stream_gauges(true, opts) do
    control = opts[:envoy_control] || EnvoyControl

    %{
      session_mesh_stream_proxy_active_streams:
        read(fn -> EnvoyControl.active_stream_count(control) end),
      session_mesh_envoy_lease_valid:
        read(fn -> if EnvoyControl.lease_valid?(control), do: 1, else: 0 end)
    }
  end

  defp stream_gauges(false, opts) do
    %{
      session_mesh_stream_proxy_active_streams:
        read(fn -> StreamProxy.active_stream_count(opts[:stream_proxy] || StreamProxy) end)
    }
  end

  defp read(fun) do
    fun.()
  rescue
    ArgumentError -> nil
  catch
    :exit, _ -> nil
  end

  defp counters(metric, keys, rows) do
    series = for {{^metric, values}, count} <- rows, do: {values, count}

    series
    |> Enum.sort()
    |> Enum.map_join(fn {values, count} ->
      labels = Enum.zip_with(keys, values, fn key, value -> ~s(#{key}="#{value}") end)
      "#{metric}{#{Enum.join(labels, ",")}} #{count}\n"
    end)
  end

  defp histogram(row) do
    count = elem(row, 2)
    micros = elem(row, 1)
    sum = if rem(micros, 1000) == 0, do: div(micros, 1000), else: micros / 1000

    buckets =
      Enum.map_join(Enum.with_index(@buckets, 3), fn {limit, i} ->
        ~s(#{@histogram}_bucket{le="#{limit}"} #{elem(row, i)}\n)
      end)

    buckets <>
      ~s(#{@histogram}_bucket{le="+Inf"} #{count}\n) <>
      "#{@histogram}_sum #{sum}\n#{@histogram}_count #{count}\n"
  end

  @usage_fields %{
    "turn" => ~w(turns actions peer_msgs wakes duration_ms)a,
    "tokens" => ~w(input_tokens cached_tokens output_tokens reasoning_tokens)a,
    "infra" => ~w(wall_sec cpu_ms memory_mib_sec snapshot_mib egress_bytes)a
  }

  @doc "Build an OTLP JSON log record from numeric usage fields only."
  @spec otel_envelope(atom() | String.t(), map()) :: map()
  def otel_envelope(kind, attrs) do
    kind = to_string(kind)
    fields = Map.get(@usage_fields, kind, [])

    attributes =
      for key <- fields,
          name = Atom.to_string(key),
          value = Map.get(attrs, key, attrs[name]),
          is_integer(value) and value >= 0,
          do: %{key: name, value: %{intValue: Integer.to_string(value)}}

    %{
      timeUnixNano: Integer.to_string(System.system_time(:nanosecond)),
      eventName: if(fields == [], do: "mesh.unknown", else: "mesh.#{kind}"),
      attributes: attributes
    }
  end
end
