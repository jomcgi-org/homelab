defmodule Mesh.Ingress.Words do
  @moduledoc """
  Word lists for readable route IDs. Each list holds 256 words, so one random
  byte picks a word without bias. A pair of words carries only 16 bits: a word ID
  is a name, never a secret, and authorization does not depend on it.
  """

  @adjectives ~w(
    agile airy alert amber ample apt aqua arctic atomic autumn azure balmy bold brave
    breezy brief bright brisk bronze calm candid careful caring cheerful chilly civic
    classic clean clear clever cloudy coastal cobalt compact cool copper coral cosy cozy
    crisp cubic curious daily dapper daring deep deft dense devoted direct dotted double
    dreamy durable dusty eager early earnest earthy east easy elder electric elegant
    eminent epic equal even exact expert fabled fair famous fast festive fine firm fluent
    fluffy focal fond formal fresh friendly frosty giant gifted gilded glad gleaming
    glossy golden good graceful grand granite grateful great happy hardy hazel hearty
    helpful hidden honest humble icy ideal indigo ivory jolly jovial joyful jubilant keen
    kind large lasting lavish leafy legal level likely lilac linear lively logical long
    loyal lucid lucky lunar magic major marble marine mellow merry mighty mild mint misty
    modern modest mossy musical native neat new nimble noble north novel oaken olive open
    optimal orange organic pastel patient peaceful pearly plain playful pleasant plucky
    polar polite prime prompt proud pure purple quick quiet radiant rapid rare ready regal
    rich robust round royal rugged rustic sage sandy scenic serene sharp shiny silent
    silken simple sincere sleek smart smooth snowy social solar solid sonic south spare
    spiral sprightly spring stable steady stellar still stoic striped strong sturdy subtle
    sunlit sunny super superb swift tall teal tender thankful thrifty tidal tidy timely
    tranquil trusty upbeat urban valiant vast velvet verdant vibrant violet vital vivid
    wavy west whole wide willing winter wise witty wooden worthy young zesty
  )

  @nouns ~w(
    almond anchor antler apple apricot arch aspen aster atlas aurora badge badger bagel
    bakery balcony bamboo banjo banner basin basket bay beacon beaver berry birch bison
    boat bonnet bonsai book bramble breeze bridge brook buffalo button cabin cactus camel
    canal candle canoe canyon cape cardinal carrot castle cavern cedar cello chalet cherry
    cider citrus cloud clover coast comet compass condor corner cottage crane crater creek
    cricket crystal cypress daisy dawn deer desert dolphin dove dragon dune eagle echo elk
    emerald falcon feather fern ferry fiddle field finch fjord flute forest fossil
    fountain fox galaxy galley garden garnet geyser ginger giraffe glacier glade globe
    grove guitar gull harbor harp harvest hawk hazelnut heather hedge heron hill honey
    horizon iguana inlet iris island jaguar jasmine jetty juniper kayak kettle kite koala
    lagoon lake lantern laurel lava lemon lentil leopard library lily linen lizard lobster
    lotus lynx magnet mango manor marsh meadow melon meteor midnight mill mirror monsoon
    moon moose mountain muffin nectar nest nutmeg oak oasis oat ocean opal orbit orchid
    osprey otter owl oyster palm panda panther papaya parrot path peach peak pebble
    pelican penguin pepper phoenix piano pine planet plateau plaza plum pond poplar
    prairie prism puffin pumpkin quail quarry quartz quill quilt raccoon rain rainbow
    raven reef ridge river robin rocket saddle saffron sail salmon sapphire satchel
    savanna sequoia shell sky sparrow spruce squirrel star stone stream summit sunrise
    tango teapot temple thicket thistle thunder tiger timber tower trail tulip tundra
    turtle valley village violin walnut waterfall willow wind wolf wren yacht zebra zephyr
    zinnia
  )

  # A wrong count would bias the choice or crash it.
  for words <- [@adjectives, @nouns] do
    256 = words |> Enum.uniq() |> length()
  end

  @adjective_table List.to_tuple(@adjectives)
  @noun_table List.to_tuple(@nouns)

  @spec adjectives() :: [String.t()]
  def adjectives, do: @adjectives

  @spec nouns() :: [String.t()]
  def nouns, do: @nouns

  @doc "One random adjective and one random noun."
  @spec pair() :: [String.t()]
  def pair do
    <<adjective, noun>> = :crypto.strong_rand_bytes(2)
    [elem(@adjective_table, adjective), elem(@noun_table, noun)]
  end

  @doc "Two different random adjectives and one random noun."
  @spec triple() :: [String.t()]
  def triple do
    case :crypto.strong_rand_bytes(3) do
      <<same, same, _>> ->
        triple()

      <<first, second, noun>> ->
        [elem(@adjective_table, first), elem(@adjective_table, second), elem(@noun_table, noun)]
    end
  end
end
