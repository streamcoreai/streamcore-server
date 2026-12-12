"""Run Python code in a Floo sandbox, as a voice-agent tool.

Floo (https://getfloo.com) runs isolated code-execution sandboxes: a
micro-VM attaches while a command runs and the sandbox is deleted when this
call returns, so nothing the code does can reach this server or persist
between calls. The ``floo-sandbox`` SDK speaks to the Floo API; it reads its
key from ``FLOO_API_KEY``, so ``FLOO_KEY`` (the name the rest of the Floo
tooling uses) is mapped onto it here. A key that belongs to one org acts in
it; for a person's key, set ``FLOO_ORG_ID`` to the org to act in.
"""

import os

from streamcoreai_plugin import StreamCoreAIPlugin

plugin = StreamCoreAIPlugin()

DEFAULT_TIMEOUT_SECONDS = 30
MAX_TIMEOUT_SECONDS = 90
# Tool results are spoken back, so cap what comes back rather than letting a
# chatty script flood the conversation.
MAX_OUTPUT_CHARS = 4000


def _api_key():
    return os.environ.get("FLOO_KEY") or os.environ.get("FLOO_API_KEY")


def _truncate(text):
    if len(text) <= MAX_OUTPUT_CHARS:
        return text
    return text[:MAX_OUTPUT_CHARS] + "\n[output truncated]"


@plugin.on_execute
def handle(params):
    code = (params.get("code") or "").strip()
    if not code:
        return "No code was provided to run."

    if not _api_key():
        return (
            "The Floo plugin is not configured: set FLOO_KEY in the server's "
            "environment to a Floo API key. See plugins/plugins/floo/README.md."
        )
    # The SDK reads FLOO_API_KEY; FLOO_KEY is accepted as the same key.
    os.environ.setdefault("FLOO_API_KEY", _api_key())

    try:
        timeout = int(params.get("timeout_seconds") or DEFAULT_TIMEOUT_SECONDS)
    except (TypeError, ValueError):
        timeout = DEFAULT_TIMEOUT_SECONDS
    timeout = max(1, min(timeout, MAX_TIMEOUT_SECONDS))

    # Imported here so a missing dependency is a spoken error on the call
    # that needs it, not a plugin that fails to load at startup.
    try:
        import floo_sandbox as modal
    except ImportError:
        return (
            "The Floo plugin's dependencies are not installed: run "
            "`pip install -r plugins/plugins/floo/requirements.txt`."
        )

    sandbox = None
    try:
        app = modal.App.lookup("streamcore", create_if_missing=True)
        sandbox = modal.Sandbox.create(
            app=app,
            image=modal.Image.debian_slim(),
            timeout=timeout + 30,
        )
        sandbox.filesystem.write_text(code, "/tmp/main.py")
        process = sandbox.exec("python3", "/tmp/main.py", timeout=timeout)
        stdout = process.stdout.read()
        stderr = process.stderr.read()
        returncode = process.wait()
    except Exception as exc:  # a failed run is a result, not a broken call
        return f"Running the code in a Floo sandbox failed: {exc}"
    finally:
        if sandbox is not None:
            try:
                sandbox.terminate()
            except Exception:
                pass

    parts = []
    if stdout.strip():
        parts.append(stdout.strip())
    if stderr.strip():
        parts.append(f"stderr:\n{stderr.strip()}")
    if returncode != 0:
        parts.append(f"The code exited with status {returncode}.")
    if not parts:
        return "The code ran in a Floo sandbox and printed nothing."
    return _truncate("\n".join(parts))


plugin.run()
