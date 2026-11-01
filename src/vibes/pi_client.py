"""Pi RPC client for communicating with pi in --mode rpc."""

from __future__ import annotations

import asyncio
from collections import deque
import json
import logging
import os
import shlex
import shutil
import uuid
from typing import Any, Optional

from .config import get_config
from .pi_sessions import PiSessionSelector
from .session_runtime import SessionRuntimes, CurrentRuntime

logger = logging.getLogger(__name__)



class _PiState:
    """Encapsulated Pi RPC client state."""

    def __init__(self) -> None:
        self.agent_proc = None
        self.agent_reader = None
        self.agent_writer = None
        self.agent_stderr = None
        self.stderr_task = None
        self.stderr_tail = deque(maxlen=100)
        self.rpc_buffer = ""
        self.session_selector = PiSessionSelector()
        self.agent_lock = asyncio.Lock()
        self.request_lock = asyncio.Lock()
        self.current_request_task: asyncio.Task | None = None
        self.model_inspecting = False
        self.active_turn_id: str | None = None
        self.model_observation = None
        self.model_token = None
        self.pending_requests: dict[str, dict] = {}
        self.request_callback = _request_callback
        self.message_queue: list[str] = []


_request_callback = None
_runtimes = SessionRuntimes(_PiState)
_state = CurrentRuntime(_runtimes)


def set_request_callback(callback):
    """Set callback for pi extension UI requests."""
    global _request_callback
    _request_callback = callback
    for _, state in _runtimes.snapshot():
        state.request_callback = callback


def respond_to_request(request_id: str, outcome: str) -> bool:
    """Respond to a pending pi extension UI request."""
    entry = _state.pending_requests.get(request_id)
    if entry and not entry["future"].done():
        entry["future"].set_result(outcome)
        return True
    return False


def reset_state() -> None:
    """Reset pi client state (primarily for tests)."""
    _state.agent_proc = None
    _state.agent_reader = None
    _state.agent_writer = None
    _state.agent_stderr = None
    _state.stderr_task = None
    _state.stderr_tail = deque(maxlen=100)
    _state.session_selector = PiSessionSelector()
    _state.agent_lock = asyncio.Lock()
    _state.request_lock = asyncio.Lock()
    _state.current_request_task = None
    _state.active_turn_id = None
    _state.model_observation = None
    _state.model_token = None
    _state.pending_requests = {}
    _state.request_callback = None
    _state.message_queue = []
    _state.rpc_buffer = ""


def is_pi_running() -> bool:
    """Check if the pi agent is currently running."""
    return _state.agent_proc is not None and _state.agent_proc.returncode is None


async def _drain_stderr(reader) -> None:
    """Continuously drain pi stderr to avoid backpressure."""
    try:
        while True:
            line = await reader.readline()
            if not line:
                break
            text = line.decode("utf-8", errors="replace").strip()
            if text:
                _state.stderr_tail.append(text)
                logger.debug("Pi stderr: %s", text)
    except asyncio.CancelledError:
        raise
    except Exception as e:
        logger.debug("Pi stderr drain stopped: %s", e)


def _connection_closed_message() -> str:
    """Build a detailed error message when the pi connection closes unexpectedly."""
    proc = _state.agent_proc
    if proc is None:
        return "Pi agent connection closed"
    code = proc.returncode
    if code is None:
        return "Pi agent connection closed"
    if _state.stderr_tail:
        tail = _state.stderr_tail[-1]
        return f"Pi agent connection closed (exit code {code}; stderr: {tail})"
    return f"Pi agent connection closed (exit code {code})"


_decoder = json.JSONDecoder(strict=False)
_MAX_RPC_BUFFER = 16 * 1024 * 1024  # 16MB
_READ_CHUNK = 524288  # 512KB
_READ_TIMEOUT = 30.0  # seconds per read() call
_STUCK_READ_THRESHOLD = 3  # read timeouts before force-skipping


async def _read_event(reader) -> dict:
    """Read one JSON event from Pi stdout.

    Pi emits newline-delimited JSON via ``JSON.stringify()``, which always
    produces valid JSON.  We use ``read()`` + ``raw_decode()`` instead of
    ``readline()`` because pipe reads can split a JSON line mid-event —
    ``readline()`` would return a partial line that fails to parse.

    ``raw_decode(strict=False)`` extracts the first complete JSON object
    from the buffer regardless of newline positions.  ``strict=False`` is
    kept as a safety margin at zero cost.
    """
    # Track consecutive read() calls that didn't yield an event.
    # If we keep reading without parsing anything, the buffer start is
    # likely stuck on a malformed event — we need to skip past it.
    reads_without_event = 0

    while True:
        # Try to extract complete JSON objects from the buffer.
        while _state.rpc_buffer:
            # Skip whitespace and find the start of the next object.
            stripped = _state.rpc_buffer.lstrip()
            if not stripped:
                _state.rpc_buffer = ""
                break

            idx = stripped.find("{")
            if idx == -1:
                _state.rpc_buffer = ""
                break
            if idx > 0:
                stripped = stripped[idx:]

            try:
                obj, end = _decoder.raw_decode(stripped)
                _state.rpc_buffer = stripped[end:]
                reads_without_event = 0
                if isinstance(obj, dict):
                    return obj
                # Parsed non-dict — discard and continue extracting.
                continue
            except json.JSONDecodeError as e:
                # Decide: incomplete (need more data) or malformed (skip)?
                # "Unterminated" means the JSON parser found a string or
                # container that wasn't closed.  This usually means the
                # event is split across read() boundaries — wait for more.
                # Non-unterminated errors (e.g. "Expecting value") near
                # the start mean the prefix is garbage — skip past it.
                if e.msg.startswith("Unterminated"):
                    # Genuinely incomplete — wait for more data.
                    _state.rpc_buffer = stripped
                    break

                # Non-unterminated error: the start of the buffer is
                # malformed.  Skip past this '{' to the next candidate.
                next_brace = stripped.find("{", 1)
                if next_brace != -1:
                    logger.debug(
                        "Pi RPC: skipping malformed prefix (%s at pos %d)",
                        e.msg, e.pos,
                    )
                    _state.rpc_buffer = stripped[next_brace:]
                    continue
                else:
                    # No more '{' — discard everything and read more.
                    _state.rpc_buffer = ""
                    break

        # Read more data from the stream.
        # Use a per-read timeout so the safety valve can fire even when
        # Pi has stopped writing (e.g. it already sent agent_end but our
        # buffer has a malformed prefix blocking extraction).
        try:
            chunk = await asyncio.wait_for(reader.read(_READ_CHUNK), timeout=_READ_TIMEOUT)
        except asyncio.TimeoutError:
            reads_without_event += 1
            if reads_without_event >= _STUCK_READ_THRESHOLD and _state.rpc_buffer:
                # We've been waiting with no new data — the buffer is
                # likely stuck on a malformed event.  Force a skip.
                first_brace = _state.rpc_buffer.find("{")
                if first_brace != -1:
                    next_brace = _state.rpc_buffer.find("{", first_brace + 1)
                    if next_brace != -1:
                        logger.warning(
                            "Pi RPC: read timeout with %d bytes buffered; skipping to next event",
                            len(_state.rpc_buffer),
                        )
                        _state.rpc_buffer = _state.rpc_buffer[next_brace:]
                        reads_without_event = 0
            continue
        except ValueError:
            logger.warning("Pi RPC: read exceeded buffer limit, clearing buffer")
            _state.rpc_buffer = ""
            reads_without_event = 0
            continue

        if not chunk:
            # EOF — connection closed.
            raise RuntimeError(_connection_closed_message())

        _state.rpc_buffer += chunk.decode("utf-8", errors="replace")
        reads_without_event += 1

        # Safety valve: if we've read many chunks without extracting a
        # single event, the buffer is probably stuck on a malformed prefix.
        # Skip past the first '{' and try the next one.
        if reads_without_event >= 20 and _state.rpc_buffer:
            first_brace = _state.rpc_buffer.find("{")
            if first_brace != -1:
                next_brace = _state.rpc_buffer.find("{", first_brace + 1)
                if next_brace != -1:
                    logger.warning(
                        "Pi RPC: stuck for %d reads (%d bytes); skipping to next event",
                        reads_without_event,
                        len(_state.rpc_buffer),
                    )
                    _state.rpc_buffer = _state.rpc_buffer[next_brace:]
                    reads_without_event = 0

        # Prevent unbounded growth.
        if len(_state.rpc_buffer) > _MAX_RPC_BUFFER:
            logger.warning("Pi RPC: buffer exceeded %d bytes, truncating", _MAX_RPC_BUFFER)
            _state.rpc_buffer = _state.rpc_buffer[-_MAX_RPC_BUFFER // 2:]
            reads_without_event = 0


async def _send_command(payload: dict) -> None:
    if _state.agent_writer is None:
        raise RuntimeError("Pi agent not connected")
    data = json.dumps(payload) + "\n"
    _state.agent_writer.write(data.encode())
    await _state.agent_writer.drain()


async def _select_idle_chat(chat_id):
    """Caller holds request_lock; inspection never borrows another chat."""
    if _state.session_selector.active == chat_id and not _state.session_selector.uncertain:
        return
    from .db import get_db
    from .sessions import SessionStore
    store = SessionStore(await get_db())
    binding = await store.backend_binding(chat_id, 'pi')
    path = await _state.session_selector.select(chat_id, send_rpc_command, persisted_path=binding['conversation_id'] if binding else None)
    if path:
        await store.bind_backend(chat_id, 'pi', path)


@_runtimes.scoped
async def change_chat_model(chat_id, *, provider=None, model_id=None, thinking_level=None,
                            expected_model=None, expected_thinking_token=None):
    """Change only a confirmed active idle chat, under the stream ownership lock."""
    if _state.request_lock.locked() or not is_pi_running():
        raise RuntimeError('Pi is unavailable or busy')
    async with _state.request_lock:
        await _select_idle_chat(chat_id)
        if expected_model is not None or expected_thinking_token is not None:
            current = await send_rpc_command({'type': 'get_state'}, timeout=2.0)
            observed = _observe_model(current)
            model = _model_rpc_data(current).get('model', {})
            selected = f"{model.get('provider')}/{model.get('id')}" if isinstance(model, dict) else None
            if selected != expected_model or observed != expected_thinking_token:
                raise RuntimeError('Model state changed; refresh before changing thinking')
            if thinking_level is not None and model.get('reasoning') is not True:
                raise ValueError('Selected model does not advertise thinking support')
        if thinking_level is not None:
            if provider is not None or model_id is not None:
                raise ValueError('Change either model or thinking level')
            catalog = await send_rpc_command({'type': 'get_available_thinking_levels'}, timeout=2.0)
            if thinking_level not in _model_rpc_list(catalog, 'levels', 16):
                raise ValueError('Unsupported thinking level')
            command = {'type': 'set_thinking_level', 'level': thinking_level}
        else:
            if not isinstance(provider, str) or not isinstance(model_id, str):
                raise ValueError('Provider and model ID required')
            catalog = await send_rpc_command({'type': 'get_available_models'}, timeout=2.0)
            models = _model_rpc_list(catalog, 'models', 500)
            if not any(isinstance(model, dict) and model.get('provider') == provider and model.get('id') == model_id for model in models):
                raise ValueError('Model unavailable')
            command = {'type': 'set_model', 'provider': provider, 'modelId': model_id}
        # Invalidate before any setter I/O: cancellation/timeout can follow a
        # committed native write and must not leave the old token replayable.
        _state.model_token = None
        result = await send_rpc_command(command, timeout=5.0)
        if not isinstance(result, dict) or not result.get('success'):
            raise RuntimeError('Pi rejected the requested change')
        state = await send_rpc_command({'type': 'get_state'}, timeout=2.0)
        _observe_model(state)
        return state


def _model_rpc_data(response):
    if isinstance(response, dict) and response.get('success') and isinstance(response.get('data'), dict):
        return response['data']
    return {}


def _model_rpc_list(response, key, limit):
    values = _model_rpc_data(response).get(key)
    return values[:limit] if isinstance(values, list) else []


def _observe_model(response):
    if not isinstance(response, dict) or not response.get('success') or not isinstance(response.get('data'), dict):
        _state.model_token = None
        return None
    data = response['data']
    model = data.get('model')
    if not isinstance(model, dict) or not all(isinstance(model.get(key), str) and model[key] for key in ('provider', 'id')):
        _state.model_token = None
        return None
    observed = (model['provider'], model['id'], data.get('thinkingLevel'), data.get('sessionFile'))
    if _state.model_token is None or observed != _state.model_observation:
        _state.model_observation = observed
        _state.model_token = uuid.uuid4().hex
    return _state.model_token


@_runtimes.scoped
async def inspect_classic_model(chat_id='default'):
    """Acquire idle native state/catalogue without sending a model prompt."""
    if _state.request_lock.locked():
        return None
    async with _state.request_lock:
        _state.model_inspecting = True
        try:
            if not is_pi_running():
                await start_pi_agent()
            if not is_pi_running():
                return None
            await _select_idle_chat(chat_id)
            state = await send_rpc_command({'type': 'get_state'}, timeout=2.0)
            token = _observe_model(state)
            if token is None:
                return None
            models = await send_rpc_command({'type': 'get_available_models'}, timeout=2.0)
            if not _model_rpc_data(models):
                return None
            try:
                levels = await send_rpc_command({'type': 'get_available_thinking_levels'}, timeout=2.0)
            except (RuntimeError, asyncio.TimeoutError):
                levels = None
            stats = await send_rpc_command({'type': 'get_session_stats'}, timeout=2.0)
            return {'state': state['data'], 'models': _model_rpc_list(models, 'models', 500),
                    'thinking_levels': _model_rpc_list(levels, 'levels', 16), 'thinking_token': token,
                    'context_usage': _model_rpc_data(stats).get('contextUsage')}
        finally:
            _state.model_inspecting = False


async def compact_owned(turn_id, owner, same, abort_requested):
    """Caller holds this session's request lock through command and abort readback."""
    if not _state.request_lock.locked() or not same():
        raise RuntimeError('Compaction ownership unavailable')
    command_id = 'compact-' + turn_id
    await _send_command({'id': command_id, 'type': 'compact'})
    response = None
    ended = None
    abort_confirmed = False
    async with asyncio.timeout(125):
        while True:
            event = await _read_event(_state.agent_reader)
            if not same():
                raise RuntimeError('Compaction owner changed')
            if event.get('type') == 'compaction_end' and event.get('reason') == 'manual':
                ended = event
            elif event.get('type') == 'response' and event.get('id') == command_id:
                response = event
            elif event.get('type') == 'response' and event.get('id') == 'abort-' + turn_id:
                if event.get('success') is not True:
                    raise RuntimeError('Abort unconfirmed')
                abort_confirmed = True
            if response is None or (abort_requested() and not abort_confirmed):
                continue
            if ended and ended.get('aborted') is True and abort_confirmed:
                return {'aborted': True}
            if response.get('success') is not True or not isinstance(response.get('data'), dict):
                raise RuntimeError('Compaction failed or suppressed')
            data = response['data']
            if not isinstance(data.get('summary'), str) or not isinstance(data.get('firstKeptEntryId'), str):
                raise RuntimeError('Compaction readback incomplete')
            return {key: data[key] for key in ('tokensBefore', 'estimatedTokensAfter')
                    if type(data.get(key)) is int and data[key] >= 0}


@_runtimes.scoped
async def inspect_model_catalog(chat_id='default'):
    """Read choices without changing contexts or consuming an active prompt stream."""
    if _state.request_lock.locked() or not is_pi_running():
        return None
    async with _state.request_lock:
        await _select_idle_chat(chat_id)
        models = await send_rpc_command({'type': 'get_available_models'}, timeout=2.0)
        if not models or not models.get('success'):
            return None
        try:
            levels = await send_rpc_command({'type': 'get_available_thinking_levels'}, timeout=2.0)
        except (RuntimeError, asyncio.TimeoutError):
            levels = None
        return {'models': models.get('data', {}).get('models', []),
                'thinking_levels': levels.get('data', {}).get('levels', []) if levels and levels.get('success') else []}


@_runtimes.scoped
async def inspect_model_state(chat_id='default'):
    """Inspect only the selected idle conversation, without switching it."""
    if _state.request_lock.locked() or not is_pi_running():
        return None
    async with _state.request_lock:
        await _select_idle_chat(chat_id)
        return await send_rpc_command({'type': 'get_state'}, timeout=2.0)


@_runtimes.scoped
async def inspect_session_stats(chat_id='default'):
    """Never steal prompt-stream events or inspect another chat's active context."""
    if _state.request_lock.locked() or not is_pi_running():
        return None
    async with _state.request_lock:
        if _state.session_selector.uncertain or _state.session_selector.active != chat_id:
            return None
        return await send_rpc_command({'type': 'get_session_stats'}, timeout=2.0)


async def send_rpc_command(payload: dict, timeout: float = 10.0) -> dict | None:
    """Send an RPC command to the Pi agent and wait for its response.

    Returns the response dict, or None if the agent is not running.
    Raises RuntimeError on communication failure or timeout.
    """
    if not is_pi_running():
        return None

    await _send_command(payload)

    # Read events until we get a "response" matching our command type.
    cmd_type = payload.get("type", "")
    try:
        while True:
            event = await asyncio.wait_for(
                _read_event(_state.agent_reader), timeout=timeout
            )
            if event.get("type") == "response" and event.get("command") == cmd_type:
                return event
            # Non-response events during command execution are possible
            # (e.g. state change notifications) — skip them.
    except asyncio.TimeoutError:
        logger.warning("Pi RPC: timed out waiting for response to %s", cmd_type)
        raise RuntimeError(f"Pi agent timed out responding to {cmd_type}")


async def send_rpc_fire_and_forget(payload: dict, *, raise_on_send_error: bool = False) -> bool:
    """Send an RPC command without waiting for a response.

    Used for commands that affect an in-progress turn (steer, abort)
    where the response is interleaved with streaming events.
    Returns True if sent successfully, False if agent not running.
    """
    if not is_pi_running():
        return False
    try:
        await _send_command(payload)
        return True
    except Exception as e:
        logger.warning("Pi RPC: failed to send %s: %s", payload.get("type"), e)
        if raise_on_send_error:
            raise
        return False


@_runtimes.scoped
async def abort_chat_turn(chat_id: str, expected_task) -> bool:
    """Cancel only the confirmed in-flight chat; never a subsequent request."""
    task = _state.current_request_task
    writer = _state.agent_writer
    if (_state.session_selector.uncertain or _state.session_selector.active != chat_id
            or not _state.request_lock.locked() or task is None or task is not expected_task or task.done()):
        return False
    # Capture ownership and signal/cancel before yielding. Calling the global
    # cancel_current_request after a drain could cancel a newly promoted turn.
    try:
        if writer is not None:
            writer.write(b'{"type":"abort"}\n')
    except Exception:
        logger.warning('Pi abort write failed; cancelling the owning task', exc_info=True)
    task.cancel()
    return True


def steer_chat_turn(chat_id: str, expected_turn: str, expected_task, message: str) -> bool:
    """Signal exactly one live owner without yielding across validation/write.

    False guarantees no write was attempted. A write exception is ambiguous and
    must never be treated as permission to replay the queued prompt.
    """
    state = _runtimes.existing(chat_id)
    if (state is None or state.session_selector.uncertain or state.session_selector.active != chat_id
            or state.active_turn_id != expected_turn or not state.request_lock.locked()
            or expected_task is None or state.current_request_task is not expected_task or expected_task.done()
            or state.agent_writer is None or state.agent_proc is None or state.agent_proc.returncode is not None):
        return False
    state.agent_writer.write((json.dumps({'type': 'steer', 'message': message}) + '\n').encode())
    return True


def cancel_current_request() -> bool:
    """Cancel the in-flight request task, releasing the request_lock.

    Called when the user sends /abort to ensure the event loop in
    send_message_multimodal is interrupted even if the parser is stuck.
    Returns True if a task was cancelled.
    """
    task = _state.current_request_task
    if task is not None and not task.done():
        task.cancel()
        logger.info("Pi RPC: cancelled in-flight request task")
        return True
    return False


def is_busy() -> bool:
    """Return True if a request is currently in-flight."""
    return _state.request_lock.locked()


def queue_message(message: str) -> None:
    """Queue a message to be sent after the current turn completes."""
    _state.message_queue.append(message)


def pop_queued_message() -> str | None:
    """Pop the next queued message, or None if empty."""
    if _state.message_queue:
        return _state.message_queue.pop(0)
    return None


async def start_pi_agent() -> bool:
    """Start pi RPC agent if not already running."""
    async with _state.agent_lock:
        if is_pi_running():
            return True

        config = get_config()
        cmd = config.effective_pi_command()
        cmd_parts = shlex.split(cmd)
        if not cmd_parts:
            raise RuntimeError("Pi agent command is empty")

        executable = cmd_parts[0]
        if not shutil.which(executable):
            raise RuntimeError(f"Pi agent executable '{executable}' not found in PATH")

        logger.info(f"Starting Pi agent: {cmd}")
        env = os.environ.copy()
        from .secure.environment_overrides import PRIVATE_VARIABLES
        for variable in PRIVATE_VARIABLES:
            env.pop(variable, None)
        env.setdefault("PYTHONUNBUFFERED", "1")
        # The Vibes-owned Pi extension uses this loopback-only API for bounded,
        # currently-selected-session message references.
        env.setdefault("VIBES_PI_TOOLS_URL", f"http://127.0.0.1:{config.port}")
        from .agent_attachments import pi_token
        env['VIBES_ATTACHMENT_TOKEN'] = pi_token(_runtimes.selected_chat())
        _state.agent_proc = await asyncio.create_subprocess_exec(
            *cmd_parts,
            stdin=asyncio.subprocess.PIPE,
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.PIPE,
            env=env,
            limit=16 * 1024 * 1024,
        )
        _state.session_selector = PiSessionSelector()
        _state.agent_reader = _state.agent_proc.stdout
        _state.agent_writer = _state.agent_proc.stdin
        _state.agent_stderr = _state.agent_proc.stderr
        _state.stderr_tail.clear()
        _state.rpc_buffer = ""
        if _state.agent_stderr is not None:
            _state.stderr_task = asyncio.create_task(_drain_stderr(_state.agent_stderr))
        return True


async def stop_pi_agent() -> None:
    """Stop every owned Pi process during application shutdown."""
    for chat_id, _ in _runtimes.snapshot():
        with _runtimes.bind(chat_id):
            await _stop_current_pi_agent()


async def _stop_current_pi_agent() -> None:
    """Stop the pi agent process."""
    async with _state.agent_lock:
        if _state.agent_proc is None:
            return
        try:
            _state.agent_proc.terminate()
            await _state.agent_proc.wait()
        except Exception as e:
            logger.warning(f"Failed to terminate pi agent: {e}")
        finally:
            if _state.stderr_task is not None:
                _state.stderr_task.cancel()
                try:
                    await _state.stderr_task
                except asyncio.CancelledError:
                    pass
                except Exception:
                    pass
            _state.agent_proc = None
            _state.agent_reader = None
            _state.agent_writer = None
            _state.agent_stderr = None
            _state.stderr_task = None
            _state.rpc_buffer = ""


def _extract_tool_status(result: dict | None) -> str | None:
    if not result:
        return None
    for block in result.get("content", []):
        if block.get("type") == "text" and block.get("text"):
            line = block["text"].splitlines()[0].strip()
            if line:
                return line[:120]
    return None


def _status_from_auto_compaction_event(event: dict[str, Any]) -> dict[str, str] | None:
    event_type = event.get("type")
    if event_type == "auto_compaction_start":
        reason = event.get("reason")
        reason_suffix = f" ({reason})" if isinstance(reason, str) and reason else ""
        return {
            "type": "tool_status",
            "title": "Context compaction",
            "status": f"Auto-compacting context{reason_suffix}…",
        }
    if event_type == "auto_compaction_end":
        if event.get("aborted"):
            if event.get("willRetry"):
                status = "Compaction interrupted, retrying…"
            else:
                status = "Compaction aborted"
        elif event.get("errorMessage"):
            status = f"Compaction failed: {event.get('errorMessage')}"
        elif event.get("result") is not None:
            status = "Compaction complete"
        else:
            status = "Compaction finished"
        return {
            "type": "tool_status",
            "title": "Context compaction",
            "status": status,
        }
    return None


def _extract_tool_args(args: Any) -> dict | None:
    if not args:
        return None
    if isinstance(args, str):
        try:
            parsed = json.loads(args)
        except json.JSONDecodeError:
            return None
        return parsed if isinstance(parsed, dict) else None
    if not isinstance(args, dict):
        return None

    nested = (
        args.get("arguments")
        or args.get("input")
        or args.get("params")
        or args.get("parameters")
        or args.get("args")
        or args.get("payload")
    )
    if isinstance(nested, dict):
        return nested
    return args


def _format_tool_title(tool_name: str, args: Any) -> str:
    record = _extract_tool_args(args)
    if not record:
        return tool_name

    detail = None
    command = record.get("command")
    if isinstance(command, str):
        detail = command

    if not detail and isinstance(record.get("commands"), list):
        commands = [item for item in record["commands"] if isinstance(item, str)]
        if commands:
            detail = " && ".join(commands)

    path = record.get("path") or record.get("filePath") or record.get("target")
    if not detail and isinstance(path, str):
        detail = path

    if not detail and isinstance(record.get("paths"), list):
        paths = [item for item in record["paths"] if isinstance(item, str)]
        if paths:
            detail = ", ".join(paths)

    filename = record.get("fileName") or record.get("filename") or record.get("file")
    if not detail and isinstance(filename, str):
        detail = filename

    url = record.get("url")
    if not detail and isinstance(url, str):
        detail = url

    query = record.get("query")
    if not detail and isinstance(query, str):
        detail = query

    if not detail:
        return tool_name

    normalized = " ".join(detail.split())
    clipped = f"{normalized[:120]}..." if len(normalized) > 120 else normalized
    return f"{tool_name}: {clipped}"


def _build_preview(text: str, max_lines: int, max_chars_per_line: int = 160) -> dict[str, Any]:
    value = (text or "").replace("\r\n", "\n")
    if not value:
        return {"text": "", "total_lines": 0}

    lines = value.split("\n")
    total_lines = sum(max(1, (len(line) + max_chars_per_line - 1) // max_chars_per_line) for line in lines)
    preview = "\n".join(lines[:max_lines])
    return {"text": preview, "total_lines": total_lines}


def _collect_text(blocks: list[dict]) -> str:
    parts = [b.get("text", "") for b in blocks if b.get("type") == "text"]
    return "".join(parts)


def _blocks_from_pi_content(content, include_text: bool = True) -> list[dict]:
    blocks: list[dict] = []
    if isinstance(content, str):
        if content and include_text:
            blocks.append({"type": "text", "text": content})
        return blocks

    if isinstance(content, dict):
        item_type = content.get("type")
        if item_type == "text":
            if include_text:
                blocks.append({"type": "text", "text": content.get("text", "")})
        elif include_text and isinstance(content.get("text"), str):
            blocks.append({"type": "text", "text": content.get("text", "")})
        elif item_type == "image":
            data = content.get("data") or content.get("content")
            mime_type = content.get("mimeType") or content.get("mime_type") or content.get("content_type")
            block = {
                "type": "image",
                "mime_type": mime_type or "application/octet-stream",
            }
            if data:
                block["data"] = data
            blocks.append(block)
        elif item_type == "file":
            data = content.get("data") or content.get("content")
            mime_type = content.get("mimeType") or content.get("mime_type") or content.get("content_type")
            name = content.get("name") or content.get("fileName")
            block = {
                "type": "file",
                "mime_type": mime_type or "application/octet-stream",
            }
            if data:
                block["data"] = data
            if name:
                block["name"] = name
            blocks.append(block)

        if "content" in content:
            blocks.extend(_blocks_from_pi_content(content.get("content"), include_text=include_text))
        return blocks

    if isinstance(content, list):
        for item in content:
            if not isinstance(item, dict):
                continue
            item_type = item.get("type")
            if item_type == "text":
                if include_text:
                    blocks.append({"type": "text", "text": item.get("text", "")})
            elif include_text and isinstance(item.get("text"), str):
                blocks.append({"type": "text", "text": item.get("text", "")})
            elif item_type == "image":
                data = item.get("data") or item.get("content")
                mime_type = item.get("mimeType") or item.get("mime_type") or item.get("content_type")
                block = {
                    "type": "image",
                    "mime_type": mime_type or "application/octet-stream",
                }
                if data:
                    block["data"] = data
                blocks.append(block)
            elif item_type == "file":
                data = item.get("data") or item.get("content")
                mime_type = item.get("mimeType") or item.get("mime_type") or item.get("content_type")
                name = item.get("name") or item.get("fileName")
                block = {
                    "type": "file",
                    "mime_type": mime_type or "application/octet-stream",
                }
                if data:
                    block["data"] = data
                if name:
                    block["name"] = name
                blocks.append(block)
            elif item_type in ("toolCall", "thinking"):
                continue
            if "content" in item:
                blocks.extend(_blocks_from_pi_content(item.get("content"), include_text=include_text))
        return blocks

    return blocks


def _blocks_from_pi_attachments(attachments: list[dict] | None) -> list[dict]:
    blocks: list[dict] = []
    if not attachments:
        return blocks

    for attachment in attachments:
        if not isinstance(attachment, dict):
            continue
        att_type = attachment.get("type")
        name = attachment.get("fileName") or attachment.get("name") or "attachment"
        mime_type = attachment.get("mimeType") or attachment.get("mime_type") or "application/octet-stream"
        content = attachment.get("content")
        if not content:
            continue
        if att_type == "image" or mime_type.startswith("image/"):
            blocks.append({
                "type": "image",
                "mime_type": mime_type,
                "data": content,
                "name": name,
            })
        else:
            blocks.append({
                "type": "file",
                "mime_type": mime_type,
                "data": content,
                "name": name,
            })

    return blocks


def _blocks_from_pi_result_details(details: dict | None) -> list[dict]:
    if not isinstance(details, dict):
        return []
    attachment = details.get("vibesAttachment")
    if not isinstance(attachment, dict):
        return []

    data = attachment.get("data")
    if not data:
        return []

    mime_type = attachment.get("mimeType") or "application/octet-stream"
    name = attachment.get("name")
    kind = attachment.get("kind")

    block = {
        "type": "image" if kind == "image" or mime_type.startswith("image/") else "file",
        "mime_type": mime_type,
        "data": data,
    }
    if name:
        block["name"] = name
    return [block]


def _has_binary_blocks(blocks: list[dict]) -> bool:
    return any(block.get("type") in ("image", "file") for block in blocks)


def _collect_tool_result_blocks(result: dict | None, tool_call_id: str | None, tool_blocks: list[dict], seen: set[str]) -> None:
    if not isinstance(result, dict):
        return
    if tool_call_id and tool_call_id in seen:
        return
    if tool_call_id:
        seen.add(tool_call_id)

    blocks = _blocks_from_pi_content(result.get("content"), include_text=False)
    if not _has_binary_blocks(blocks):
        blocks.extend(_blocks_from_pi_result_details(result.get("details")))

    tool_blocks.extend(blocks)


def _build_extension_request(event: dict) -> dict | None:
    method = event.get("method")
    request_id = event.get("id")
    if not method or not request_id:
        return None

    title = event.get("title") or "Pi Request"
    description = event.get("message") or ""
    tool_call = {
        "title": title,
        "description": description,
        "kind": method,
        "rawInput": event,
    }

    options: list[dict] = []
    if method == "confirm":
        options = [
            {"optionId": "confirm", "name": "Confirm", "kind": "allow_once"},
            {"optionId": "cancel", "name": "Cancel", "kind": "reject_once"},
        ]
    elif method == "select":
        raw_options = event.get("options", [])
        for opt in raw_options:
            if isinstance(opt, dict):
                value = opt.get("value") or opt.get("label") or opt.get("name")
                label = opt.get("label") or opt.get("name") or value
            else:
                value = str(opt)
                label = str(opt)
            if value is None:
                continue
            options.append({"optionId": value, "name": label})
    else:
        return None

    return {
        "request_id": request_id,
        "tool_call": tool_call,
        "options": options,
    }


def _extract_text_from_pi_message(message: dict | None) -> str:
    if not isinstance(message, dict):
        return ""

    parts: list[str] = []

    def _walk(node) -> None:
        if isinstance(node, str):
            if node:
                parts.append(node)
            return
        if isinstance(node, dict):
            text = node.get("text")
            if isinstance(text, str):
                parts.append(text)
            if "content" in node:
                _walk(node.get("content"))
            return
        if isinstance(node, list):
            for item in node:
                _walk(item)

    _walk(message.get("content"))
    if parts:
        return "".join(parts)

    text = message.get("text")
    return text if isinstance(text, str) else ""


def _message_content_score(message: dict | None) -> int:
    if not isinstance(message, dict):
        return -1
    score = len(_extract_text_from_pi_message(message).strip())
    content = message.get("content")
    score += len(_blocks_from_pi_content(content, include_text=True))
    attachments = message.get("attachments")
    if isinstance(attachments, list):
        score += len(attachments)
    return score


async def _respond_extension_request(request_id: str, method: str, outcome: str | None) -> None:
    if outcome in (None, "cancel", "cancelled"):
        response = {"type": "extension_ui_response", "id": request_id, "cancelled": True}
    elif method == "confirm":
        response = {
            "type": "extension_ui_response",
            "id": request_id,
            "confirmed": outcome == "confirm",
        }
    else:
        response = {"type": "extension_ui_response", "id": request_id, "value": outcome}
    await _send_command(response)


@_runtimes.scoped
async def send_message_multimodal(content: str, thread_id: Optional[int] = None, status_callback=None, *, chat_id=None, session_store=None) -> dict:
    """Send a message to the pi agent and return multimodal response."""
    # Try to acquire the lock with a short timeout — if another request
    # is in flight, wait briefly in case it's about to finish (e.g. after
    # an /abort).  If still locked, return busy.
    try:
        await asyncio.wait_for(_state.request_lock.acquire(), timeout=5.0)
    except asyncio.TimeoutError:
        return {
            "text": "[Pi agent is busy, please try again]",
            "content": [{"type": "text", "text": "[Pi agent is busy, please try again]"}],
            "cancelled": False,
        }

    try:
        # Store a reference to the current task so /abort can cancel it.
        _state.current_request_task = asyncio.current_task()
        try:
            await start_pi_agent()
            if not is_pi_running():
                return {
                    "text": "[Error: Pi agent not running]",
                    "content": [{"type": "text", "text": "[Error: Pi agent not running]"}],
                    "cancelled": False,
                }

            if chat_id is not None or _state.session_selector.active != 'default' or _state.session_selector.uncertain:
                target_chat = chat_id or 'default'
                if session_store is not None:
                    binding = await session_store.backend_binding(target_chat, 'pi')
                    path = await _state.session_selector.select(target_chat, send_rpc_command,
                        persisted_path=binding['conversation_id'] if binding else None)
                    if path:
                        await session_store.bind_backend(target_chat, 'pi', path)
                else:
                    await _state.session_selector.select(target_chat, send_rpc_command)
            await _send_command({"type": "prompt", "message": content})

            draft_text = ""
            thought_text = ""
            final_message = None
            terminal_error = None
            completed_messages = []
            saw_turn_end = False
            finalized_from_collected = False
            agent_messages: list[dict] = []
            tool_blocks: list[dict] = []
            tool_calls_seen: set[str] = set()
            tool_titles: dict[str, str] = {}

            def remember_tool_title(tool_call_id: str | None, tool_name: str, args: Any) -> str:
                title = _format_tool_title(tool_name, args)
                if tool_call_id:
                    tool_titles[tool_call_id] = title
                return title

            def lookup_tool_title(tool_call_id: str | None, tool_name: str, args: Any = None) -> str:
                if tool_call_id and tool_call_id in tool_titles:
                    return tool_titles[tool_call_id]
                return _format_tool_title(tool_name, args)

            _STALL_WARN_INTERVAL = 30  # seconds before showing stall warning

            while True:
                try:
                    config = get_config()
                    event_timeout = config.pi_agent_end_timeout_s if saw_turn_end else config.pi_response_timeout_s

                    if event_timeout > 0:
                        # Use a shorter inner timeout so we can broadcast stall
                        # warnings while still respecting the overall timeout.
                        remaining = event_timeout
                        while remaining > 0:
                            interval = min(_STALL_WARN_INTERVAL, remaining)
                            try:
                                event = await asyncio.wait_for(
                                    _read_event(_state.agent_reader), timeout=interval
                                )
                                break  # got an event
                            except asyncio.TimeoutError:
                                remaining -= interval
                                if remaining > 0 and status_callback:
                                    await status_callback({
                                        "type": "tool_status",
                                        "title": "Waiting for model",
                                        "status": f"No events for {int(event_timeout - remaining)}s…",
                                    })
                        else:
                            # Exhausted all remaining time — raise as outer timeout.
                            raise asyncio.TimeoutError()
                    else:
                        event = await _read_event(_state.agent_reader)
                except asyncio.TimeoutError:
                    if saw_turn_end or final_message or draft_text or thought_text:
                        logger.warning("Pi RPC: timed out waiting for agent_end; finalizing from collected content")
                        if status_callback:
                            await status_callback({
                                "type": "tool_status",
                                "title": "Response stalled",
                                "status": "Finalizing from partial content…",
                            })
                        finalized_from_collected = True
                        break
                    if status_callback:
                        await status_callback({
                            "type": "tool_status",
                            "title": "Response stalled",
                            "status": "No content received — giving up",
                        })
                    raise RuntimeError("Pi agent timed out waiting for response")
                except RuntimeError as e:
                    if "connection closed" in str(e).lower() and (saw_turn_end or final_message or draft_text):
                        logger.warning(
                            "Pi RPC: connection closed before agent_end; finalizing from collected content"
                        )
                        finalized_from_collected = True
                        break
                    raise

                event_type = event.get("type")

                if status_callback:
                    compaction_status = _status_from_auto_compaction_event(event)
                    if compaction_status:
                        await status_callback(compaction_status)
                        continue

                if event_type == 'message_end':
                    message = event.get('message', {})
                    if isinstance(message, dict) and message.get('role') == 'assistant':
                        if message.get('stopReason') == 'error':
                            error = message.get('errorMessage')
                            terminal_error = error[:2000] if isinstance(error, str) and error else 'Pi provider failed'
                        elif message.get('stopReason') in {'stop', 'length'}:
                            terminal_error = None
                elif event_type == 'auto_retry_start':
                    # A retry may recover; a transient failure is not terminal.
                    terminal_error = None
                elif event_type == 'auto_retry_end' and event.get('success') is False:
                    error = event.get('finalError')
                    terminal_error = error[:2000] if isinstance(error, str) and error else 'Pi provider failed after retries'
                elif event_type == "message_update":
                    delta = event.get("assistantMessageEvent", {})
                    delta_type = delta.get("type")
                    if delta_type == "text_delta":
                        chunk = delta.get("delta", "")
                        if chunk:
                            delta_reset = not draft_text
                            draft_text += chunk
                            if status_callback:
                                preview = _build_preview(draft_text, max_lines=8)
                                await status_callback({
                                    "type": "message_chunk",
                                    "text": preview["text"],
                                    "total_lines": preview["total_lines"],
                                    "kind": "draft",
                                    "mode": "replace",
                                    "delta": chunk,
                                    "delta_reset": delta_reset,
                                })
                    elif delta_type == "thinking_delta":
                        chunk = delta.get("delta", "")
                        if chunk:
                            delta_reset = not thought_text
                            thought_text += chunk
                            if status_callback:
                                preview = _build_preview(thought_text, max_lines=8)
                                await status_callback({
                                    "type": "thought_chunk",
                                    "text": preview["text"],
                                    "total_lines": preview["total_lines"],
                                    "delta": chunk,
                                    "delta_reset": delta_reset,
                                })
                    continue

                if event_type == "tool_execution_start":
                    if status_callback:
                        title = remember_tool_title(
                            event.get("toolCallId"),
                            event.get("toolName", "Tool"),
                            event.get("args") or event.get("arguments"),
                        )
                        await status_callback({
                            "type": "tool_call", "title": title,
                            "tool_call_id": event.get('toolCallId'),
                            "tool_name": event.get('toolName', 'Tool'), "status": 'running',
                        })
                    continue

                if event_type == "tool_execution_update":
                    if status_callback:
                        status_text = _extract_tool_status(event.get("partialResult")) or "Running"
                        title = lookup_tool_title(
                            event.get("toolCallId"),
                            event.get("toolName", "Tool"),
                            event.get("args") or event.get("arguments"),
                        )
                        partial = event.get('partialResult') or {}
                        blocks = partial.get('content', []) if isinstance(partial, dict) else []
                        output = '\n'.join(block.get('text', '') for block in blocks
                                           if isinstance(block, dict) and block.get('type') == 'text')
                        await status_callback({
                            'type': 'tool_output', 'title': title, 'status': 'running',
                            'tool_call_id': event.get('toolCallId'), 'tool_name': event.get('toolName', 'Tool'),
                            'content': output, 'replace_output': True, 'native_status': status_text,
                        })
                    continue

                if event_type == "tool_execution_end":
                    if status_callback:
                        status_text = "Error" if event.get("isError") else "Done"
                        tool_call_id = event.get("toolCallId")
                        title = lookup_tool_title(
                            tool_call_id,
                            event.get("toolName", "Tool"),
                            event.get("args") or event.get("arguments"),
                        )
                        if tool_call_id:
                            tool_titles.pop(tool_call_id, None)
                        result = event.get('result') or {}
                        blocks = result.get('content', []) if isinstance(result, dict) else []
                        output = '\n'.join(block.get('text', '') for block in blocks
                                           if isinstance(block, dict) and block.get('type') == 'text')
                        state = 'failed' if event.get('isError') else 'completed'
                        if output:
                            await status_callback({'type': 'tool_output', 'title': title, 'status': state,
                                'tool_call_id': tool_call_id, 'tool_name': event.get('toolName', 'Tool'),
                                'content': output, 'replace_output': True})
                        await status_callback({'type': 'tool_status', 'title': title, 'status': state,
                            'tool_call_id': tool_call_id, 'tool_name': event.get('toolName', 'Tool'),
                            'native_status': status_text})

                    _collect_tool_result_blocks(
                        event.get("result"),
                        event.get("toolCallId"),
                        tool_blocks,
                        tool_calls_seen,
                    )
                    continue

                if event_type == "extension_ui_request":
                    request_id = event.get("id")
                    method = event.get("method")
                    if not request_id or not method:
                        continue

                    request_payload = _build_extension_request(event)
                    if request_payload and _state.request_callback:
                        future = asyncio.get_event_loop().create_future()
                        _state.pending_requests[request_id] = {"future": future, "method": method}
                        await _state.request_callback(request_payload)

                        timeout_ms = event.get("timeout")
                        timeout = timeout_ms / 1000 if timeout_ms else get_config().permission_timeout
                        try:
                            outcome = await asyncio.wait_for(future, timeout=timeout)
                        except asyncio.TimeoutError:
                            outcome = "cancelled"
                        finally:
                            _state.pending_requests.pop(request_id, None)

                        await _respond_extension_request(request_id, method, outcome)
                    else:
                        await _respond_extension_request(request_id, method, "cancelled")
                    continue

                if event_type == "turn_end":
                    saw_turn_end = True
                    candidate = event.get("message")
                    if isinstance(candidate, dict):
                        final_message = candidate
                        if candidate.get('role') == 'assistant' and candidate.get('stopReason') in {'stop', 'length'}:
                            completed_messages.append(candidate)
                        if not draft_text:
                            draft_text = _extract_text_from_pi_message(candidate)
                    continue

                if event_type == "agent_end":
                    messages = event.get("messages", [])
                    agent_messages = [msg for msg in messages if isinstance(msg, dict)]
                    assistants = [m for m in agent_messages if m.get('role') == 'assistant']
                    if assistants and assistants[-1].get('stopReason') == 'error':
                        error = assistants[-1].get('errorMessage')
                        terminal_error = error[:2000] if isinstance(error, str) and error else 'Pi provider failed'
                    elif assistants and assistants[-1].get('stopReason') in {'stop', 'length'}:
                        terminal_error = None
                    best_assistant = final_message if isinstance(final_message, dict) else None

                    for msg in agent_messages:
                        if msg.get("role") == "assistant":
                            if _message_content_score(msg) > _message_content_score(best_assistant):
                                best_assistant = msg

                    final_message = completed_messages[-1] if completed_messages else best_assistant
                    if final_message and not draft_text:
                        draft_text = _extract_text_from_pi_message(final_message)

                    for msg in agent_messages:
                        if msg.get("role") == "toolResult":
                            _collect_tool_result_blocks(
                                msg,
                                msg.get("toolCallId"),
                                tool_blocks,
                                tool_calls_seen,
                            )
                    break

            if terminal_error:
                return {'error': terminal_error, 'text': '', 'content': [], 'cancelled': False}

            if not final_message and (draft_text or tool_blocks):
                content = []
                if draft_text:
                    content.append({"type": "text", "text": draft_text})
                final_message = {"content": content}

            if not final_message and finalized_from_collected and thought_text:
                final_message = {"content": [{"type": "text", "text": thought_text}]}

            if not final_message:
                return {
                    "text": "[No response from pi agent]",
                    "content": [{"type": "text", "text": "[No response from pi agent]"}],
                    "cancelled": False,
                }

            content_blocks = []
            content_blocks.extend(_blocks_from_pi_content(final_message.get("content")))
            content_blocks.extend(_blocks_from_pi_attachments(final_message.get("attachments")))
            if tool_blocks:
                content_blocks.extend(tool_blocks)

            text = _collect_text(content_blocks) or draft_text or _extract_text_from_pi_message(final_message)

            if not text and agent_messages:
                for msg in reversed(agent_messages):
                    if msg.get("role") != "assistant":
                        continue
                    fallback_text = _extract_text_from_pi_message(msg)
                    if fallback_text:
                        text = fallback_text
                        if not content_blocks:
                            content_blocks.extend(_blocks_from_pi_content(msg.get("content")))
                            content_blocks.extend(_blocks_from_pi_attachments(msg.get("attachments")))
                        break

            if not content_blocks and text:
                content_blocks = [{"type": "text", "text": text}]

            return {
                "text": text,
                "content": content_blocks,
                "prior_responses": [
                    {'text': _extract_text_from_pi_message(message),
                     'content': _blocks_from_pi_content(message.get('content'))}
                    for message in completed_messages[:-1]
                ] if len(completed_messages) > 1 else [],
                "cancelled": False,
            }

        except asyncio.CancelledError:
            logger.warning("Pi RPC: request cancelled (likely via /abort)")
            return {
                "text": "[Request cancelled]",
                "content": [{"type": "text", "text": "[Request cancelled]"}],
                "cancelled": True,
                "cancel_reason": "abort",
            }
        except Exception as e:
            logger.error(f"Error communicating with pi agent: {e}", exc_info=True)
            return {
                "error": str(e)[:2000] or 'Pi request failed',
                "text": f"[Error: {e}]",
                "content": [{"type": "text", "text": f"[Error: {e}]"}],
                "cancelled": False,
            }
    finally:
        _state.current_request_task = None
        _state.request_lock.release()
