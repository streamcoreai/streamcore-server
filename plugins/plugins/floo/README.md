# Floo Plugin

Run Python code in an isolated [Floo](https://getfloo.com) sandbox from a
voice conversation, and hear what it prints. Floo runs sandboxes for agents:
a micro-VM attaches while a command runs, the sandbox has no access to this
server or the user's files, and this plugin deletes the sandbox after every
call, so nothing persists between calls.

The tool is `floo.run_code`. It is confirmation-gated, like sending email:
the agent says what it is about to run and the user agrees before anything
executes.

## Setup

1. Install the dependencies (Python 3.10+):

   ```bash
   pip install -r plugins/plugins/floo/requirements.txt
   ```

2. Create a Floo API key under **API keys** at
   [app.getfloo.com/settings](https://app.getfloo.com/settings) and set it
   in the server's environment. A key that belongs to one org acts in it;
   for a person's key, also set `FLOO_ORG_ID` to the org to act in.

   ```bash
   export FLOO_KEY="..."
   # export FLOO_ORG_ID="..."   # only for a person's key
   ```

3. Enable the plugin in `config.toml` (it ships disabled, like the GitHub
   and Codex plugins, so a deployment without a Floo key is unaffected):

   ```toml
   [plugins.config."floo.run_code"]
   enabled = true
   ```

4. Restart the server. Plugins are discovered at startup.

## How it works

Each call creates a fresh sandbox from a Debian slim image, writes the code
to `/tmp/main.py`, runs it with a deadline (30 seconds by default, 90 at
most), and returns stdout, stderr, and the exit status, truncated to a
length worth speaking. The sandbox is terminated in a `finally` block, so a
failed run leaves nothing behind.

Floo also runs production web apps for agents (hosting, Postgres, auth,
scheduled jobs, and storage) through its MCP server at
`https://api.getfloo.com/mcp`; see
[getfloo.com/docs/guides/mcp](https://getfloo.com/docs/guides/mcp). This
plugin only uses the sandbox.
