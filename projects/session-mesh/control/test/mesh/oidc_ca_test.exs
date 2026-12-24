defmodule Mesh.OIDCCATest do
  # MESH_OIDC_CA_FILE is process-global.
  use ExUnit.Case, async: false
  alias Mesh.{Config, OptInSup}

  @env "MESH_OIDC_CA_FILE"

  setup do
    previous = System.get_env(@env)
    System.delete_env(@env)

    on_exit(fn ->
      if previous, do: System.put_env(@env, previous), else: System.delete_env(@env)
    end)

    {:ok, config} =
      Config.validate(%{
        wedges: %{
          ingress: %{
            enabled: true,
            auth_host: "auth.example.net",
            oidc_authorize_url: "https://idp.example.net/authorize",
            oidc_token_url: "https://idp.example.net/token",
            oidc_jwks_url: "https://idp.example.net/jwks",
            oidc_issuer: "https://idp.example.net/",
            oidc_client_id: "mesh",
            oidc_client_secret_env: "MESH_OIDC_CLIENT_SECRET"
          }
        }
      })

    %{opts: [config: config, oidc_finch: __MODULE__.Finch]}
  end

  defp finch(opts) do
    {:ok, {_, children}} = OptInSup.init(opts)

    [{spec, options}] =
      for %{start: {Finch, :start_link, [options]}} = spec <- children, do: {spec, options}

    {spec, options}
  end

  test "the default pool keeps the public roots", %{opts: opts} do
    assert {_, [name: __MODULE__.Finch]} = finch(opts)
    System.put_env(@env, "")
    assert {_, [name: __MODULE__.Finch]} = finch(opts)
  end

  test "the environment or an option selects a verified private CA", %{opts: opts} do
    transport = fn options -> options[:pools].default[:conn_opts][:transport_opts] end

    System.put_env(@env, "/etc/mesh/oidc-ca/ca.crt")
    {spec, options} = finch(opts)
    assert options[:name] == __MODULE__.Finch
    assert transport.(options) == [verify: :verify_peer, cacertfile: "/etc/mesh/oidc-ca/ca.crt"]
    # Finch validates the pool options when it starts.
    assert Process.alive?(start_supervised!(spec))

    {_, options} = finch([oidc_ca_file: "/run/ca.pem"] ++ opts)
    assert transport.(options) == [verify: :verify_peer, cacertfile: "/run/ca.pem"]
  end
end
