defmodule Mesh.Fuzz do
  @moduledoc """
  Seeded random cases for the property tests.

  A case is a context and a list of plain items. Each shorter list is a case too,
  so a failure shrinks:

      seed -> {context, items} -> check -> shrink on failure

  `<PREFIX>_SEEDS` sets the number of seeds, and `<PREFIX>_SEED` the first one.
  """
  import ExUnit.Assertions

  # Fewer seeds can miss a rare outcome, so a short run does not check coverage.
  @coverage_seeds 100

  @doc """
  Checks each seed. `check` gets the context and the items, raises on a failure
  and returns the outcomes that it saw. Each outcome in `cover` must occur.
  """
  def run(prefix, seeds, cover, generate, check) do
    first = env(prefix <> "_SEED", 1)
    seeds = env(prefix <> "_SEEDS", seeds)

    seen =
      for seed <- first..(first + seeds - 1)//1, reduce: MapSet.new() do
        seen ->
          :rand.seed(:exsss, {seed, 0x5EED, 0xC0DE})
          {context, items} = generate.()

          case attempt(check, context, items) do
            {:ok, outcomes} ->
              MapSet.union(seen, MapSet.new(outcomes))

            {:error, message} ->
              report(prefix, seed, context, items, message, check)
          end
      end

    if seeds >= @coverage_seeds,
      do: assert(cover -- MapSet.to_list(seen) == [], "the seeds miss an outcome")

    :ok
  end

  defp report(prefix, seed, context, items, message, check) do
    fails = fn items ->
      with {:error, message} <- attempt(check, context, items), do: message, else: (_ -> nil)
    end

    {items, message} = shrink(items, message, fails)

    flunk("""
    #{prefix}_SEED=#{seed} fails
    context: #{inspect(context, limit: :infinity)}
    items: #{inspect(items, pretty: true, limit: :infinity, printable_limit: :infinity)}
    #{message}
    """)
  end

  defp attempt(check, context, items) do
    {:ok, check.(context, items)}
  rescue
    error -> {:error, Exception.format(:error, error, Enum.take(__STACKTRACE__, 4))}
  catch
    kind, reason -> {:error, Exception.format(kind, reason)}
  end

  @doc "Drops items, and then parts of each item that ends with a list, while the rest still fails."
  def shrink(items, message, fails) do
    {items, message} = drop(items, message, fails, max(div(length(items), 2), 1))

    Enum.reduce(0..(length(items) - 1)//1, {items, message}, fn i, {items, message} ->
      item = Enum.at(items, i)
      last = is_tuple(item) and tuple_size(item) > 0 and tuple_size(item) - 1

      if last && is_list(elem(item, last)) do
        put = &List.replace_at(items, i, put_elem(item, last, &1))
        parts = elem(item, last)
        {parts, message} = drop(parts, message, &fails.(put.(&1)), max(div(length(parts), 2), 1))
        {put.(parts), message}
      else
        {items, message}
      end
    end)
  end

  defp drop(items, message, _, 0), do: {items, message}

  defp drop(items, message, fails, size) do
    smaller =
      Enum.find_value(0..(length(items) - 1)//size, fn start ->
        rest = Enum.take(items, start) ++ Enum.drop(items, start + size)
        if message = fails.(rest), do: {rest, message}
      end)

    case smaller do
      nil -> drop(items, message, fails, div(size, 2))
      {rest, message} -> drop(rest, message, fails, min(size, max(length(rest), 1)))
    end
  end

  defp env(name, default) do
    case System.get_env(name) do
      nil -> default
      text -> String.to_integer(text)
    end
  end

  ## Generator parts

  def one_in(n), do: :rand.uniform(n) == 1
  def some(max, fun), do: for(_ <- 1..:rand.uniform(max), do: fun.())
  def subset(list), do: Enum.filter(list, fn _ -> one_in(2) end)
  def space, do: Enum.random(["", "", "", " ", "  ", "\t"])

  def mixed_case(text) do
    case :rand.uniform(3) do
      1 -> text
      2 -> String.upcase(text)
      3 -> for <<c <- text>>, into: "", do: Enum.random([&String.upcase/1, &String.downcase/1]).(<<c>>)
    end
  end
end
