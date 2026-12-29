defmodule Mesh.EnvoyHeadersPropertyTest do
  @moduledoc """
  MESH-5 and MESH-6 on the wire: random requests and responses go through

      raw client -> Envoy -> ext_authz -> Envoy -> Mesh.StreamProxy -> upstream

  so the parser of Envoy and both rewrites must agree. MESH_INGRESS_FUZZ_SEEDS
  sets the number of seeds, and MESH_INGRESS_FUZZ_SEED the first one.
  """
  use ExUnit.Case
  import Mesh.EnvoyFixture, only: [setup_mesh: 3]
  import Mesh.EnvoyWire
  alias Mesh.Fuzz
  alias Mesh.EnvoyWire.Upstream
  alias Mesh.Ingress.Login
  alias Mesh.IngressCorpus, as: Corpus

  if !Mesh.EnvoyFixture.binary(), do: @moduletag(skip: "requires Envoy 1.40.2")
  @moduletag :tmp_dir
  @moduletag timeout: 180_000

  @env "MESH_INGRESS_FUZZ"
  @seeds 200

  setup %{tmp_dir: dir} do
    responses = start_supervised!({Agent, fn -> [] end})
    ctx = setup_mesh(__MODULE__, dir, {Upstream, {self(), responses}})
    {:ok, code} = Login.issue_handoff_code(ctx.principal, ctx.route.route_id, ctx.opts)
    {:ok, session} = Login.exchange_handoff_code(code, ctx.route.route_id, ctx.opts)

    Map.merge(ctx, %{responses: responses, session: session, identity: identity(ctx.route), joined: true})
  end

  test "random requests reach the upstream clean, or do not reach it", ctx do
    generate = fn -> {Enum.random([:http1, :http2]), Corpus.request("mesh")} end

    Fuzz.run(@env, @seeds, [:http1, :http2, :denied], generate, fn protocol, items ->
      check_request(ctx, protocol, items)
    end)
  end

  test "random responses reach the browser without reserved or Domain cookies", ctx do
    generate = fn -> {Enum.random([:http1, :http2]), Corpus.response()} end

    Fuzz.run(@env, @seeds, [:http1, :http2], generate, fn protocol, items ->
      check_response(ctx, protocol, items)
    end)
  end

  test "edge cases of the wire format", ctx do
    check_edge_cases(ctx)
  end

  test "a browser session works from each Cookie field and never reaches the upstream", ctx do
    check_session(ctx, ctx.session.cookie_name <> "=" <> ctx.session.cookie_value)
  end

  test "a second mesh cookie in another field denies a valid session", ctx do
    check_second_session(ctx, ctx.session.cookie_name <> "=" <> ctx.session.cookie_value)
  end

  test "a Connection field cannot remove the verified identity from an upgrade", ctx do
    check_connection(ctx)
  end
end
