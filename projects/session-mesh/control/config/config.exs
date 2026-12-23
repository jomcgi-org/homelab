import Config

config :session_mesh, start_supervisor: config_env() != :test
