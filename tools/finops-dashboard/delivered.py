"""Read a GitHub GraphQL export without making network requests."""

import argparse
import json
from pathlib import Path


def repository_issues(export):
    pages = export if isinstance(export, list) else [export]
    for page in pages:
        if isinstance(page, dict) and page.get("errors"):
            raise ValueError("GitHub export contains GraphQL errors")
        try:
            nodes = page["data"]["repository"]["issues"]["nodes"]
        except (KeyError, TypeError):
            raise ValueError("expected a GitHub issue export with repository issues") from None
        if not isinstance(nodes, list):
            raise ValueError("expected a list of GitHub issues in the export")
        for issue in nodes:
            number = issue.get("number") if isinstance(issue, dict) else None
            if type(number) is not int or number < 1:
                raise ValueError("GitHub export must contain positive integer issue numbers")
            yield issue


def delivered_issues(export):
    delivered = {}
    for issue in repository_issues(export):
        labels = {label["name"] for label in issue["labels"]["nodes"]}
        closures = issue["timelineItems"]["nodes"]
        if not issue["closedAt"] or not labels.intersection({"feature", "bug"}) or not closures:
            continue
        closer = closures[-1].get("closer") or {}
        if closer.get("__typename") == "PullRequest" and closer.get("merged") is True:
            delivered[issue["number"]] = issue["closedAt"]
    return delivered


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("export", type=Path)
    args = parser.parse_args()
    print(json.dumps(delivered_issues(json.loads(args.export.read_text(encoding="utf-8"))), sort_keys=True))
