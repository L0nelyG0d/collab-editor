"""Check the production RDS log export configuration without AWS access."""

from pathlib import Path
import re
import unittest


class RdsLogExportTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.main_tf = (Path(__file__).resolve().parents[1] / "main.tf").read_text()

    def resource(self, resource_type, name):
        block = re.search(
            rf'^resource "{resource_type}" "{name}" \{{\n(.*?)^\}}',
            self.main_tf,
            re.MULTILINE | re.DOTALL,
        )
        self.assertIsNotNone(block, f"Missing resource {resource_type}.{name}")
        return block[1]

    def test_postgresql_log_export_uses_precreated_seven_day_group(self):
        instance = self.resource("aws_db_instance", "main")
        self.assertRegex(instance, r'(?m)^  enabled_cloudwatch_logs_exports\s*=\s*\["postgresql"\]\s*$')

        group = self.resource("aws_cloudwatch_log_group", "rds_postgresql")
        identifier = re.search(r"(?m)^  identifier\s*=\s*(\S+)", instance)
        self.assertIsNotNone(identifier, "The DB instance must have a configured identifier")
        group_name = f'/aws/rds/instance/${{{identifier[1]}}}/postgresql'
        self.assertRegex(group, rf'(?m)^  name\s*=\s*"{re.escape(group_name)}"\s*$')
        self.assertRegex(group, r"(?m)^  retention_in_days\s*=\s*7\s*$")
        self.assertRegex(
            instance,
            r"(?m)^  depends_on\s*=\s*\[aws_cloudwatch_log_group\.rds_postgresql\]\s*$",
        )


if __name__ == "__main__":
    unittest.main()
