defmodule Mesh.HostnameTest do
  use ExUnit.Case, async: true
  alias Mesh.Config
  alias Mesh.Ingress.{Hostname, Words}

  @domain "apps.example.net"
  @hex "0123456789abcdef0123456789abcdef"

  test "each word list holds 256 different lowercase ASCII words" do
    for words <- [Words.adjectives(), Words.nouns()] do
      assert length(words) == 256
      assert Enum.uniq(words) == words
      assert Enum.all?(words, &(&1 =~ ~r/\A[a-z]{3,10}\z/))
    end

    assert Words.adjectives() -- Words.nouns() == Words.adjectives()

    for _ <- 1..500 do
      assert [adjective, noun] = Words.pair()
      assert adjective in Words.adjectives() and noun in Words.nouns()
      assert [first, second, last] = Words.triple()
      assert first != second and last in Words.nouns()
      assert first in Words.adjectives() and second in Words.adjectives()
    end
  end

  test "the default format mints 128 random bits in hex" do
    for id <- [
          Hostname.mint_route_id(),
          Hostname.mint_route_id(:hex),
          Hostname.mint_route_id(:hex, shard: "a", taken?: fn _ -> true end)
        ] do
      assert Hostname.hex_route_id?(id)
    end
  end

  test "words use two, then three words, then the hex form" do
    id = Hostname.mint_route_id(:words, shard: "b2")
    assert ["b2", adjective, noun] = String.split(id, "-")
    assert adjective in Words.adjectives() and noun in Words.nouns()
    assert Hostname.word_route_id?(id, "b2")
    refute Hostname.word_route_id?(id, "a")
    refute Hostname.word_route_id?(id, nil)

    pairs_taken = fn id -> length(String.split(id, "-")) == 3 end
    three = Hostname.mint_route_id(:words, shard: "a", taken?: pairs_taken)
    assert ["a", _, _, _] = String.split(three, "-")
    assert Hostname.word_route_id?(three, "a")

    all = Hostname.mint_route_id(:words, shard: "a", taken?: fn _ -> true end)
    assert Hostname.hex_route_id?(all)

    for shard <- ["", "A", "a-b", String.duplicate("a", 17)],
        do: assert_raise(ArgumentError, fn -> Hostname.mint_route_id(:words, shard: shard) end)
  end

  test "a minted word ID skips the taken and the reserved ones" do
    parent = self()

    # Refuse the first ID that the minter offers, and accept the second one.
    taken? = fn id ->
      send(parent, {:offered, id})
      is_nil(Process.put(:offered, true))
    end

    id = Hostname.mint_route_id(:words, taken?: taken?)
    assert length(String.split(id, "-")) == 3
    assert_received {:offered, _}
    assert_received {:offered, ^id}
    refute_received {:offered, _}

    pairs = for a <- Words.adjectives(), n <- Words.nouns(), do: "a-#{a}-#{n}"
    id = Hostname.mint_route_id(:words, reserved_aliases: pairs)
    assert length(String.split(id, "-")) == 4
  end

  test "an alias is one DNS label that no other route form can have" do
    for name <- ["preview", "my-app", "a", "0", "x" <> String.duplicate("a", 62), "a-brave-otter"],
        do: assert(Hostname.valid_alias?(name), name)

    for name <- [
          "",
          "-a",
          "a-",
          "A",
          "a.b",
          "a_b",
          "a b",
          "a\n",
          "é",
          nil,
          :preview,
          String.duplicate("a", 64),
          "www",
          "auth",
          "mesh",
          "admin",
          "login",
          @hex,
          "a-" <> @hex,
          "shard0-" <> @hex
        ] do
      refute Hostname.valid_alias?(name), inspect(name)
      assert {:error, :invalid_host} = Hostname.format_named_host(name, @domain)
    end

    refute Hostname.valid_alias?("billing-ui", ["billing-ui"])
    assert {:ok, "preview." <> @domain} = Hostname.format_named_host("preview", @domain)

    assert {:error, :invalid_host} =
             Hostname.format_named_host("billing-ui", @domain, reserved_aliases: ["billing-ui"])
  end

  test "the labels of an auth host below the sandbox domain are reserved" do
    reserved = fn auth_host ->
      Hostname.reserved_aliases(%{
        auth_host: auth_host,
        sandbox_domain: @domain,
        named_routes: %{reserved_aliases: ["billing-ui"]}
      })
    end

    assert reserved.("sign-in." <> @domain) == ["billing-ui", "sign-in"]
    assert reserved.("SIGN-IN." <> String.upcase(@domain)) == ["billing-ui", "sign-in"]
    assert reserved.("eu.sign-in." <> @domain) == ["billing-ui", "eu", "sign-in"]
    assert reserved.("sign-in.example.org") == ["billing-ui"]
    assert reserved.("sign-in.not" <> @domain) == ["billing-ui"]
    assert reserved.(nil) == ["billing-ui"]
  end

  test "format_host accepts words and aliases only with their option" do
    id = "a-brave-otter"
    assert {:error, :invalid_host} = Hostname.format_host("a", id, @domain)
    assert {:error, :invalid_host} = Hostname.format_host("a", id, @domain, [])
    words = [route_id_format: :words]
    assert {:ok, "a-brave-otter." <> @domain} = Hostname.format_host("a", id, @domain, words)
    assert {:error, :invalid_host} = Hostname.format_host("b", id, @domain, words)
    assert {:ok, "a-" <> _} = Hostname.format_host("a", @hex, @domain, words)

    reserved = [reserved_aliases: [id]] ++ words
    assert {:error, :invalid_host} = Hostname.format_host("a", id, @domain, reserved)
    assert {:ok, _} = Hostname.format_host("a", "a-calm-otter", @domain, reserved)

    named = [route_kind: :named]
    assert {:error, :invalid_host} = Hostname.format_host(nil, "preview", @domain, named)

    assert {:ok, "preview." <> @domain} =
             Hostname.format_host(nil, "preview", @domain, [named_routes: true] ++ named)
  end

  test "parse_host/3 is strict by default" do
    host = "a-#{@hex}.#{@domain}"
    assert Hostname.parse_host(host, @domain, []) == Hostname.parse_host(host, @domain)
    off = Hostname.hostname_opts(config: Config.default())
    assert off == [allow_words: false, allow_named: false]

    assert {:ok, %{shard: "a", route_id: @hex, kind: :ephemeral}} =
             Hostname.parse_host(host, @domain, off)

    for label <- ["a-brave-otter", "preview"], opts <- [[], off] do
      assert {:error, :invalid_host} = Hostname.parse_host("#{label}.#{@domain}", @domain, opts)
    end
  end

  test "parse_host/3 reads word and alias labels" do
    words = [allow_words: true, allow_named: false]
    host = "a-brave-otter.#{@domain}"

    assert {:ok, %{shard: "a", route_id: "a-brave-otter", host: ^host, port: 8443, kind: :word}} =
             Hostname.parse_host(String.upcase(host) <> ":8443", @domain, words)

    assert {:ok, %{shard: "a", route_id: "a-brave-calm-otter"}} =
             Hostname.parse_host("a-brave-calm-otter.#{@domain}", @domain, words)

    for label <- ["preview", "a-otter", "a-brave-calm-red-otter", "a-brave-0tter"],
        do: assert({:error, :invalid_host} = Hostname.parse_host("#{label}.#{@domain}", @domain, words))

    # The label of an alias can look like a word ID, so the route table decides.
    named = [allow_words: false, allow_named: true]

    for label <- ["preview", "a-brave-otter", "x"] do
      assert {:ok, %{shard: nil, route_id: ^label, port: nil, kind: :label}} =
               Hostname.parse_host("#{label}.#{@domain}", @domain, named)
    end

    assert {:ok, %{shard: "a", route_id: @hex, kind: :ephemeral}} =
             Hostname.parse_host("a-#{@hex}.#{@domain}", @domain, named)
  end

  test "no option accepts a second label or a malformed authority" do
    opts = [allow_words: true, allow_named: true]

    for host <- [
          "x.preview.#{@domain}",
          "a.a-#{@hex}.#{@domain}",
          "preview.sub.#{@domain}",
          "preview.#{@domain}.invalid",
          "preview.#{@domain}.",
          "preview.not#{@domain}",
          @domain,
          "." <> @domain,
          "-preview.#{@domain}",
          "preview-.#{@domain}",
          "pre_view.#{@domain}",
          "preview.#{@domain}:0",
          "preview.#{@domain}:65536",
          "preview.#{@domain}:80:81",
          "preview.#{@domain}/x",
          "preview.#{@domain}\n",
          "a@preview.#{@domain}",
          String.duplicate("a", 64) <> "." <> @domain,
          nil
        ] do
      assert {:error, :invalid_host} = Hostname.parse_host(host, @domain, opts)
    end
  end
end
