defmodule Mesh.Ingress.LaunchPage do
  @moduledoc "HTML of the launcher on the auth host. Every value goes through `escape/1`."

  @style """
  :root{color-scheme:light dark}
  body{font:16px/1.5 system-ui,sans-serif;margin:0 auto;max-width:28rem;padding:2rem 1rem}
  label{display:block;margin:1rem 0 .25rem}
  input,select,button{box-sizing:border-box;font:inherit;min-height:2.75rem;padding:.5rem;width:100%}
  button{margin-top:1.5rem}
  """

  def form(zones) do
    options = Enum.map(zones, &"<option value=\"#{escape(&1)}\">#{escape(&1)}</option>")

    page("Start an app", """
    <form method="post" action="/.mesh/launch">
    <label for="zone">Zone</label>
    <select id="zone" name="zone" required>#{options}</select>
    <label for="name">App name</label>
    <input id="name" name="name" required maxlength="48" pattern="[a-z0-9]([a-z0-9\\-]*[a-z0-9])?" \
    autocapitalize="none" autocomplete="off" spellcheck="false" aria-describedby="hint">
    <p id="hint">Use lowercase letters, digits and hyphens. The name of an app that exists opens that app.</p>
    <button>Start</button>
    </form>
    """)
  end

  def starting(name) do
    page("Starting #{name}…", "<p>This page opens the app when it is ready.</p>")
  end

  def error(title, message) do
    page(title, """
    <p>#{escape(message)}</p>
    <p><a href="/.mesh/launch">Back to the launcher</a></p>
    """)
  end

  defp page(title, body) do
    """
    <!doctype html>
    <html lang="en">
    <head>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>#{escape(title)}</title>
    <style>#{@style}</style>
    </head>
    <body>
    <h1>#{escape(title)}</h1>
    #{body}
    </body>
    </html>
    """
  end

  defp escape(value), do: Plug.HTML.html_escape(value)
end
