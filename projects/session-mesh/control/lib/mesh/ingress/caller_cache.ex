defmodule Mesh.Ingress.CallerCache do
  @moduledoc """
  Opt-in short-TTL cache for verified ingress bearer callers.

  Disabled by default (`caller_cache_ttl_ms: 0`). Stores only HMAC-SHA256
  digests keyed by a per-incarnation random secret and runtime adapter scope,
  never raw bearer tokens and never negative outcomes.

  With the warm path of `Mesh.Ingress.EnvoyControl`, Envoy keeps a copy of each
  entry until the same time. It gets the digest and the secret, not the token.
  """
  use GenServer
  alias Mesh.{Principal, Runtime}
  alias Mesh.Ingress.EnvoyControl

  @default_max_entries 10_000
  @sweep_interval_ms 5_000

  def start_link(opts \\ []) do
    name = Keyword.get(opts, :name, __MODULE__)
    GenServer.start_link(__MODULE__, Keyword.put(opts, :name, name), name: name)
  end

  @spec verify(binary(), keyword()) :: {:ok, Principal.t()} | {:error, atom()}
  def verify(token, opts) when is_binary(token) and token != "" do
    ttl = ttl_ms(opts)

    if ttl > 0 do
      verify_cached(token, ttl, opts)
    else
      Runtime.verify_caller(token, opts)
    end
  end

  def verify(_, _), do: {:error, :unauthorized}

  @doc "The secret of the digests, or nil without a cache."
  @spec key(keyword()) :: binary() | nil
  def key(opts) do
    with true <- ttl_ms(opts) > 0,
         {:ok, salt, _} <- lookup_meta(table_name(opts)) do
      salt
    else
      _ -> nil
    end
  end

  @spec clear(keyword()) :: :ok
  def clear(opts \\ []) do
    table = table_name(opts)

    case :ets.lookup(table, :meta) do
      [{:meta, _, _} = meta] ->
        :ets.delete_all_objects(table)
        :ets.insert(table, meta)
        :ok

      _ ->
        :ok
    end
  rescue
    ArgumentError -> :ok
  end

  defp verify_cached(token, ttl, opts) do
    table = table_name(opts)

    case lookup_meta(table) do
      {:ok, salt, max_entries} ->
        key = cache_key(salt, token, opts)

        case lookup_entry(table, key) do
          {:ok, principal, mono_exp} ->
            # Envoy asked, so it does not have this entry.
            share(key, principal, mono_exp, opts)
            {:ok, principal}

          :miss ->
            case Runtime.verify_caller(token, opts) do
              {:ok, %Principal{} = principal} = ok ->
                mono_exp = put_entry(table, key, principal, ttl, max_entries)
                if mono_exp, do: share(key, principal, mono_exp, opts)
                ok

              error ->
                error
            end
        end

      :unavailable ->
        Runtime.verify_caller(token, opts)
    end
  end

  defp lookup_meta(table) do
    case :ets.lookup(table, :meta) do
      [{:meta, salt, max_entries}] when is_binary(salt) -> {:ok, salt, max_entries}
      _ -> :unavailable
    end
  rescue
    ArgumentError -> :unavailable
  end

  defp lookup_entry(table, key) do
    now_mono = System.monotonic_time(:millisecond)

    case :ets.lookup(table, key) do
      [{^key, %Principal{} = principal, mono_exp}] ->
        if now_mono < mono_exp and not Principal.expired?(principal) do
          {:ok, principal, mono_exp}
        else
          :ets.delete(table, key)
          :miss
        end

      _ ->
        :miss
    end
  rescue
    ArgumentError -> :miss
  end

  defp put_entry(table, key, %Principal{} = principal, ttl, max_entries) do
    remaining_ms =
      DateTime.to_unix(principal.expires_at, :millisecond) - System.system_time(:millisecond)

    if remaining_ms > 0 do
      effective_ttl = min(ttl, remaining_ms)
      mono_exp = System.monotonic_time(:millisecond) + effective_ttl
      size = :ets.info(table, :size)

      if is_integer(size) and size <= max_entries do
        :ets.insert(table, {key, principal, mono_exp})
        mono_exp
      end
    end
  rescue
    ArgumentError -> nil
  end

  defp share({:entry, _, digest}, principal, mono_exp, opts) do
    left = mono_exp - System.monotonic_time(:millisecond)
    if left > 0, do: EnvoyControl.put_caller(digest, principal, left, opts)
  end

  defp cache_key(salt, token, opts) do
    {module, runtime_opts} = Runtime.adapter(opts)
    scope = {module, runtime_opts |> Keyword.delete(:timeout) |> Enum.sort()}
    digest = :crypto.mac(:hmac, :sha256, salt, token)
    {:entry, scope, digest}
  end

  @doc false
  def ttl_ms(opts) do
    ingress = if opts[:config], do: opts[:config].wedges.ingress, else: %{}
    ttl = Keyword.get(opts, :caller_cache_ttl_ms, Map.get(ingress, :caller_cache_ttl_ms, 0))
    if is_integer(ttl) and ttl > 0, do: ttl, else: 0
  end

  defp table_name(opts), do: opts[:caller_cache] || __MODULE__

  @impl true
  def init(opts) do
    table = opts[:name] || __MODULE__
    max_entries = opts[:max_entries] || @default_max_entries
    sweep_ms = opts[:sweep_interval_ms] || @sweep_interval_ms
    salt = :crypto.strong_rand_bytes(32)

    :ets.new(table, [:named_table, :public, read_concurrency: true, write_concurrency: true])
    :ets.insert(table, {:meta, salt, max_entries})

    timer = Process.send_after(self(), :sweep, sweep_ms)
    {:ok, %{table: table, sweep_ms: sweep_ms, timer: timer}}
  end

  @impl true
  def handle_info(:sweep, state) do
    now_mono = System.monotonic_time(:millisecond)

    :ets.select_delete(state.table, [
      {{{:entry, :_, :_}, :_, :"$1"}, [{:"=<", :"$1", now_mono}], [true]}
    ])

    timer = Process.send_after(self(), :sweep, state.sweep_ms)
    {:noreply, %{state | timer: timer}}
  end
end
