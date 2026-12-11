"""Send a message with the Telegram Bot API using only the standard library."""

import http.client
import json
import random
import time
import urllib.error
import urllib.request

API = "https://api.telegram.org"


class TelegramError(Exception):
    """Raised when Telegram refuses the message or stays unreachable. Never contains the token."""


def send_message(
    token: str,
    chat_id: str,
    text: str,
    *,
    opener=urllib.request.urlopen,
    sleep=time.sleep,
    attempts: int = 3,
    timeout: float = 5.0,
) -> None:
    """Retry on network errors, 429 and 5xx with exponential backoff and jitter; fail fast on 4xx."""
    url = f"{API}/bot{token}/sendMessage"
    payload = json.dumps(
        {"chat_id": chat_id, "text": text, "link_preview_options": {"is_disabled": True}}
    ).encode()

    last_error = "unknown error"
    for attempt in range(1, attempts + 1):
        request = urllib.request.Request(
            url, data=payload, headers={"Content-Type": "application/json"}, method="POST"
        )
        retry_after = None
        try:
            with opener(request, timeout=timeout) as response:
                body = json.loads(response.read() or b"{}")
            if body.get("ok"):
                return
            last_error = f"Telegram answered ok=false: {body.get('description', '')}"
            give_up = True
        except urllib.error.HTTPError as error:
            status = error.code
            description, retry_after = _error_details(error)
            last_error = f"Telegram HTTP {status}: {description}"
            give_up = status < 500 and status != 429
        except (urllib.error.URLError, TimeoutError, OSError) as error:
            # str(error) can include the request URL, which contains the token.
            last_error = f"Telegram unreachable: {type(error).__name__}"
            give_up = False
        except Exception as error:  # noqa: BLE001 - e.g. InvalidURL quotes the URL with the token
            last_error = f"Telegram request failed: {type(error).__name__}"
            # A malformed token (InvalidURL) never works; a broken response may on retry.
            give_up = isinstance(error, http.client.InvalidURL)

        if give_up or attempt == attempts:
            raise TelegramError(last_error)
        delay = retry_after if retry_after is not None else (2 ** (attempt - 1)) + random.uniform(0, 0.5)
        sleep(min(delay, 10))

    raise TelegramError(last_error)


def _error_details(error) -> tuple[str, float | None]:
    try:
        body = json.loads(error.read() or b"{}")
    except (ValueError, OSError):
        return "", None
    retry_after = (body.get("parameters") or {}).get("retry_after")
    return str(body.get("description", "")), float(retry_after) if retry_after else None
