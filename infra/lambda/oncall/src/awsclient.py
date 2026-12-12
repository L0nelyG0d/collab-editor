"""boto3 clients with short timeouts, so a slow AWS API cannot push the page past the Lambda timeout."""

_CONFIG = {"connect_timeout": 3, "read_timeout": 5, "retries": {"max_attempts": 2, "mode": "standard"}}
# For optional evidence (the Loki token in SSM): one attempt, at most ~4 s.
_FAST_CONFIG = {"connect_timeout": 2, "read_timeout": 2, "retries": {"max_attempts": 1, "mode": "standard"}}


def client(service: str, *, fast: bool = False):
    import boto3  # Provided by the Lambda Python runtime; imported lazily for unit tests.
    from botocore.config import Config

    return boto3.client(service, config=Config(**(_FAST_CONFIG if fast else _CONFIG)))
