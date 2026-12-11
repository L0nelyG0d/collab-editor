"""Optional AI summary of the diagnostic evidence with the Gemini API (generateContent).

Only alarm data, public commit metadata and ALB metrics are sent: never secrets or user data.
Any failure returns None and the rule-based diagnosis is sent alone.
"""

import json
import urllib.request

ENDPOINT = "https://generativelanguage.googleapis.com/v1beta/models/{model}:generateContent"
MAX_SUMMARY_CHARS = 900

PROMPT = """You are the on-call assistant for collab-editor, a collaborative document editor
(Go API + React SPA + PostgreSQL on AWS EKS behind an ALB; deploys go through GitHub Actions and Helm).
A production alarm fired. Using ONLY the evidence below, answer in at most 6 short lines of plain text:
1) suspected root cause, 2) affected endpoint or component, 3) whether the recent deploy is a likely cause,
4) the single recommended next action (rollback command if a deploy is suspected).
If the evidence is not enough, say so instead of guessing. No markdown.

Alarm: {alarm}
Rule-based findings: {findings}
Evidence: {evidence}"""


def summarize(api_key: str, model: str, alarm: dict, findings: dict, evidence: dict, *, opener=urllib.request.urlopen,
              timeout: float = 8.0) -> str | None:
    if not api_key:
        return None
    body = {
        "contents": [
            {
                "role": "user",
                "parts": [
                    {
                        "text": PROMPT.format(
                            alarm=json.dumps(alarm, ensure_ascii=False),
                            findings=json.dumps(findings, ensure_ascii=False, default=str),
                            evidence=json.dumps(evidence, ensure_ascii=False, default=str),
                        )
                    }
                ],
            }
        ],
        "generationConfig": {"maxOutputTokens": 2048},
    }
    request = urllib.request.Request(
        ENDPOINT.format(model=model),
        data=json.dumps(body).encode(),
        # The key goes in a header, never in the URL, so it cannot appear in error messages.
        headers={"Content-Type": "application/json", "x-goog-api-key": api_key},
        method="POST",
    )
    try:
        with opener(request, timeout=timeout) as response:
            data = json.loads(response.read())
    except Exception:  # noqa: BLE001 - any failure leaves the rule-based packet
        return None
    try:
        parts = data["candidates"][0]["content"]["parts"]
    except (KeyError, IndexError, TypeError):
        return None
    text = "".join(part.get("text", "") for part in parts if isinstance(part, dict)).strip()
    if not text:
        return None
    return text[:MAX_SUMMARY_CHARS]
