defmodule Mesh.MCP do
  @moduledoc "Stateless JSON-RPC transport over the verified caller's live session."
  alias Mesh.{Audit, Policy, Session, SessionSup, Topic}

  @string %{type: "string", minLength: 1}
  @strings %{type: "array", items: @string}
  @topic %{
    type: "object",
    properties: %{kind: @string, key: @string},
    required: ["kind", "key"],
    additionalProperties: false
  }
  @send_args %{"target" => @string, "payload" => %{}, "topic" => @topic}
  @tools [
    {"attach", "Open or resume this actor's session",
     %{"session_epoch" => %{type: "integer", minimum: 0}}, []},
    {"park", "Suspend this actor after a grace period if its inbox stays empty",
     %{"grace_ms" => %{type: "integer"}, "parked_ttl_s" => %{type: "integer"}}, []},
    {"detach", "End this session", %{}, []},
    {"mesh_inbox", "Read unacknowledged, untrusted messages",
     %{"limit" => %{type: "integer", minimum: 1},
       "wait_ms" => %{type: "integer", minimum: 0, maximum: 10_000}}, []},
    {"ack", "Acknowledge message IDs", %{"msg_ids" => @strings}, ["msg_ids"]},
    {"set_topics", "Replace advisory topics", %{"topics" => %{type: "array", items: @topic}},
     ["topics"]},
    {"peers", "Discover visible peers and topic provenance", %{"topic" => @topic}, []},
    {"notify", "Send a message to a peer", @send_args, ["target", "payload"]},
    {"ask", "Request a single reply",
     Map.put(@send_args, "timeout_s", %{type: "integer", minimum: 1, maximum: 3600}),
     ["target", "payload"]},
    {"reply", "Answer an ask with its opaque reply token",
     %{"reply_token" => @string, "payload" => %{}}, ["reply_token", "payload"]},
    {"expose", "Expose a named endpoint to a narrower audience",
     %{"endpoint" => @string, "allow_principals" => @strings, "allow_groups" => @strings,
       "allow_zones" => @strings, "alias" => @string},
     ["endpoint"]},
    {"unexpose", "Remove an exposed route", %{"route_id" => @string}, ["route_id"]}
  ]

  @service_call {"service_call", "Ask an eligible specialist for a single reply",
                 %{
                   "service" => @string,
                   "payload" => %{},
                   "timeout_s" => %{type: "integer", minimum: 1, maximum: 3600}
                 }, ["service", "payload"]}
  @pool_tools @tools ++ [@service_call]
  @actions Map.new(@pool_tools, fn {name, _, _, _} -> {name, String.to_atom(name)} end)

  defp tools(opts) do
    case opts[:config] do
      %{extensions: %{service_pool: %{enabled: true}}} -> @pool_tools
      _ -> @tools
    end
  end

  def handle(%{"jsonrpc" => "2.0", "id" => id, "method" => method} = request, principal, opts)
      when is_binary(id) or is_integer(id) do
    params = Map.get(request, "params", %{})

    if method != "tools/call", do: touch(principal, opts)

    case request(method, params, principal, opts) do
      {:ok, result} -> {200, %{jsonrpc: "2.0", id: id, result: result}}
      {:error, reason} -> error(id, reason)
    end
  end

  def handle(%{"jsonrpc" => "2.0", "method" => "notifications/initialized"}, principal, opts) do
    touch(principal, opts)
    {202, nil}
  end

  def handle(_, _, _), do: error(nil, :invalid_request)

  # Handshake and capability requests also count as activity but do not require an attachment.
  defp touch(principal, opts) do
    if opts[:http_lease_ms] || opts[:http_attachment_lease_ms],
      do: SessionSup.owner(principal, Keyword.put(opts, :mcp_activity, true))
  end

  def error(id, reason) do
    {status, code} =
      case reason do
        :parse_error -> {400, -32700}
        :invalid_request -> {400, -32600}
        :method_not_found -> {404, -32601}
        :invalid_params -> {400, -32602}
        :unauthorized -> {401, -32001}
        :forbidden -> {403, -32003}
        :not_found -> {404, -32004}
        :stale_epoch -> {409, -32009}
        :route_id_reused -> {409, -32009}
        :stale_route_epoch -> {409, -32009}
        :policy_lag -> {503, -32053}
        :policy_lagging -> {503, -32053}
        :overloaded -> {429, -32029}
        _ -> {503, -32603}
      end

    {status, %{jsonrpc: "2.0", id: id, error: %{code: code, message: Atom.to_string(reason)}}}
  end

  defp request("initialize", params, _, _) when is_map(params) do
    version = params["protocolVersion"]
    supported = ~w(2024-11-05 2025-03-26 2025-06-18 2025-11-25)

    {:ok,
     %{
       protocolVersion: if(version in supported, do: version, else: List.last(supported)),
       capabilities: %{tools: %{listChanged: false}},
       serverInfo: %{name: "mesh", version: "0.1.0"}
     }}
  end

  defp request("tools/list", _, _, opts) do
    tools =
      for {name, description, properties, required} <- tools(opts) do
        %{
          name: name,
          description: description,
          inputSchema: %{
            type: "object",
            properties: properties,
            required: required,
            additionalProperties: false
          }
        }
      end

    {:ok, %{tools: tools}}
  end

  defp request("tools/call", %{"name" => name} = params, principal, opts) do
    with {:ok, result} <- call(principal, name, Map.get(params, "arguments", %{}), opts) do
      {:ok,
       %{
         content: [%{type: "text", text: Jason.encode!(result)}],
         structuredContent: result,
         isError: false
       }}
    end
  end

  defp request("tools/call", _, principal, opts) do
    touch(principal, opts)
    {:error, :invalid_params}
  end

  defp request(_, _, _, _), do: {:error, :method_not_found}

  def call(principal, name, args, opts) do
    with {_, _, properties, required} <- List.keyfind(tools(opts), name, 0),
         true <- is_map(args) and Enum.all?(required, &Map.has_key?(args, &1)),
         true <- Enum.all?(args, fn {key, value} -> valid?(properties[key], value) end),
         {:ok, result} <- execute(name, args, principal, Keyword.put(opts, :mcp_activity, true)) do
      Audit.record(
        Map.fetch!(@actions, name),
        %{tenant_id: principal.tenant_id, actor_id: principal.actor_id},
        server: opts[:audit_server] || Audit
      )

      {:ok, result}
    else
      nil ->
        touch(principal, opts)
        if name == "service_call", do: {:error, :not_found}, else: {:error, :method_not_found}

      false ->
        touch(principal, opts)
        {:error, :invalid_params}

      error -> error
    end
  end

  @arrival_poll_ms 100

  defp await_arrival(principal, opts, deadline) do
    with {:ok, pid} <- SessionSup.lookup({:actor, principal.tenant_id, principal.actor_id}, opts),
         {:ok, {_, 0}} = none <- Session.arrivals(pid, principal, opts) do
      left = deadline - System.monotonic_time(:millisecond)

      if left > 0 do
        Process.sleep(min(left, @arrival_poll_ms))
        await_arrival(principal, opts, deadline)
      else
        none
      end
    end
  end

  defp valid?(%{type: "string"}, value), do: is_binary(value) and String.trim(value) != ""

  defp valid?(%{type: "integer"} = spec, n),
    do: is_integer(n) and n >= Map.get(spec, :minimum, n) and n <= Map.get(spec, :maximum, n)

  defp valid?(%{type: "array", items: item}, list),
    do: is_list(list) and Enum.all?(list, &valid?(item, &1))

  defp valid?(%{type: "object"}, %{"kind" => kind, "key" => key} = topic),
    do: map_size(topic) == 2 and valid?(@string, kind) and valid?(@string, key)

  defp valid?(spec, _), do: spec == %{}

  defp execute("attach", args, principal, opts) do
    verified = opts[:session_epoch]
    requested = args["session_epoch"] || 0

    if is_integer(verified) and requested > verified do
      {:error, :invalid_params}
    else
      opts = Keyword.put(opts, :session_epoch, verified || requested)
      with {:ok, _} <- SessionSup.attach(principal, opts), do: {:ok, %{state: "attached"}}
    end
  end

  defp execute("detach", _, principal, opts) do
    with {:ok, pid} <- SessionSup.lookup({:actor, principal.tenant_id, principal.actor_id}, opts),
         :ok <- Session.detach(pid, principal, opts),
         do: {:ok, %{state: "detached"}}
  end

  defp execute("service_call", args, principal, opts) do
    opts = Keyword.put(opts, :timeout_s, args["timeout_s"])
    Mesh.ServicePool.call_service(principal, args["service"], args["payload"], opts)
  end

  # A harness calls this in the grace window of its park, and attaches when the
  # count is not zero. The answer to a parked session has no messages, and it
  # leaves the suspend as it is: only an attach or an arrival cancels that.
  defp execute("mesh_inbox", %{"wait_ms" => wait} = args, principal, opts) do
    case await_arrival(principal, opts, System.monotonic_time(:millisecond) + wait) do
      {:ok, {:attached, _}} -> execute("mesh_inbox", Map.delete(args, "wait_ms"), principal, opts)
      {:ok, {:parked, count}} -> {:ok, %{messages: [], pending_count: count}}
      error -> error
    end
  end

  defp execute(name, args, principal, opts) do
    with {:ok, pid} <- SessionSup.owner(principal, opts) do
      case name do
        "park" ->
          Session.park(pid, principal, args, opts)

        "mesh_inbox" ->
          with {:ok, messages} <- Session.mesh_inbox(pid, args["limit"] || :all, opts),
               do: {:ok, %{messages: messages}}

        "ack" ->
          with {:ok, n} <- Session.ack(pid, args["msg_ids"], opts), do: {:ok, %{acknowledged: n}}

        "set_topics" ->
          topics =
            Enum.map(args["topics"], fn t ->
              %Topic{kind: t["kind"], key: t["key"], source: :claimed}
            end)

          with {:ok, topics} <- Session.set_topics(pid, topics, opts), do: {:ok, %{topics: topics}}

        "peers" ->
          with {:ok, _} <- Session.discover(pid, opts), do: peers(principal, args["topic"], opts)

        "notify" ->
          Session.notify(
            principal,
            args["target"],
            args["payload"],
            Keyword.merge(opts, topic: args["topic"], sender_session: pid)
          )

        "ask" ->
          opts = Keyword.merge(opts, topic: args["topic"], timeout_s: args["timeout_s"])
          Session.ask(pid, principal, args["target"], args["payload"], opts)

        "reply" ->
          opts = Keyword.put(opts, :sender_session, pid)
          with {:ok, status} <- Session.reply(principal, args["reply_token"], args["payload"], opts),
               do: {:ok, %{status: status}}

        "expose" ->
          route = %{
            endpoint: args["endpoint"],
            allow_groups: args["allow_groups"],
            allow_zones: args["allow_zones"],
            allow_principals: args["allow_principals"]
          }

          route = if args["alias"], do: Map.put(route, :alias, args["alias"]), else: route
          Session.expose(pid, route, opts)

        "unexpose" ->
          with :ok <- Session.unexpose(pid, args["route_id"], opts), do: {:ok, %{removed: true}}
      end
    end
  end

  defp peers(caller, topic, opts) do
    group =
      if topic,
        do: {:topic, caller.tenant_id, topic["kind"], topic["key"]},
        else: {:tenant, caller.tenant_id}

    members = :pg.get_members(opts[:pg] || :mesh_pg, group)

    Enum.reduce_while(members, {:ok, %{peers: []}}, fn pid, {:ok, acc} = result ->
      with {:ok, %{principal: other, topics: topics}} <- Session.discover(pid, opts),
           true <- other.actor_id != caller.actor_id,
           {:ok, ^pid} <- SessionSup.lookup({:actor, other.tenant_id, other.actor_id}, opts),
           :allow <- Policy.authorize(caller, other, :discover, opts) do
        peer = %{actor_id: other.actor_id, zone: other.zone, topics: Enum.map(topics, &Topic.to_map/1)}
        {:cont, {:ok, %{peers: [peer | acc.peers]}}}
      else
        {:error, reason} = error when reason in [:policy_lag, :policy_lagging] -> {:halt, error}
        _ -> {:cont, result}
      end
    end)
  end
end
