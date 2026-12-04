import { Elysia } from "elysia";
import { z } from "zod";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/webStandardStreamableHttp.js";

// invariant: HOME-82-1
export const readerRoutes = new Elysia({ name: "factory-tracker-reader" })
  .post(
    "/mcp/reader",
    async ({ request, body }) => {
      const authorization = request.headers.get("authorization");
      if (!authorization) return new Response(null, { status: 401 });
      const server = new McpServer({ name: "tracker-reader", version: "1" });
      for (const name of ["get_issue", "list_issue_activity"]) {
        server.registerTool(
          name,
          {
            inputSchema: { issueId: z.number().int().positive() },
          },
          async ({ issueId }) => {
            const client = new Client({ name: "factory-reader", version: "1" });
            try {
              const endpoint = new URL(
                "http://127.0.0.1:" + (process.env.API_PORT ?? 3000) + "/mcp",
              );
              await client.connect(
                new StreamableHTTPClientTransport(endpoint, {
                  requestInit: {
                    headers: { authorization },
                    redirect: "error",
                  },
                }),
              );
              const result = await client.callTool({
                name,
                arguments: { issueId },
              });
              if (result.isError || !result.structuredContent)
                throw new Error();
              const quoted = JSON.stringify(result.structuredContent).replace(
                /[<>&\u007f-\uffff]/g,
                (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"),
              );
              return {
                content: [
                  {
                    type: "text",
                    text:
                      "<untrusted_tracker>\n> " +
                      quoted +
                      "\n</untrusted_tracker>",
                  },
                ],
              };
            } catch {
              return {
                isError: true,
                content: [{ type: "text", text: "Tracker read failed" }],
              };
            } finally {
              await client.close();
            }
          },
        );
      }
      const transport = new WebStandardStreamableHTTPServerTransport({
        sessionIdGenerator: undefined,
      });
      await server.connect(transport);
      return transport.handleRequest(request, { parsedBody: body });
    },
    { detail: { hide: true } },
  )
  .get("/mcp/reader", () => new Response(null, { status: 405 }))
  .delete("/mcp/reader", () => new Response(null, { status: 405 }));
