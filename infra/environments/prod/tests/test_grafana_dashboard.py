"""The database panels of the Grafana dashboard name the instance (#381)."""

import json
import pathlib
import unittest

DASHBOARD = pathlib.Path(__file__).resolve().parents[4] / "deploy/grafana/collab-editor-prod.json"


def cloudwatch_targets(panels):
    for panel in panels:
        yield from cloudwatch_targets(panel.get("panels", []))
        for target in panel.get("targets", []):
            if target.get("datasource", {}).get("type") == "cloudwatch":
                yield panel["title"], target


class DashboardTest(unittest.TestCase):
    def test_dimension_variables_are_strings(self):
        # Grafana replaces a variable in a dimension only when the value is a
        # string; in a list "$db_instance" is sent to AWS as it is.
        targets = list(cloudwatch_targets(json.loads(DASHBOARD.read_text())["panels"]))
        self.assertEqual(len(targets), 3)
        for title, target in targets:
            self.assertEqual(target["dimensions"], {"DBInstanceIdentifier": "$db_instance"}, title)


if __name__ == "__main__":
    unittest.main()
