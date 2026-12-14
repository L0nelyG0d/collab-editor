"""Check the production DNS zone configuration without AWS access (#11)."""

from pathlib import Path
import re
import unittest

PROD = Path(__file__).resolve().parents[1]


class DnsZoneTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.main_tf = (PROD / "main.tf").read_text()
        cls.variables_tf = (PROD / "variables.tf").read_text()
        cls.outputs_tf = (PROD / "outputs.tf").read_text()
        cls.tfvars = (PROD / "dns.auto.tfvars").read_text()

    def resource(self, resource_type, name):
        block = re.search(
            rf'^resource "{resource_type}" "{name}" \{{\n(.*?)^\}}',
            self.main_tf,
            re.MULTILINE | re.DOTALL,
        )
        self.assertIsNotNone(block, f"Missing resource {resource_type}.{name}")
        return block[1]

    def test_zone_is_managed_and_protected(self):
        zone = self.resource("aws_route53_zone", "main")
        self.assertRegex(zone, r"(?m)^  name\s*=\s*var\.hosted_zone_name\s*$")
        self.assertRegex(zone, r"prevent_destroy\s*=\s*true")

    def test_records_use_the_managed_zone(self):
        self.assertNotIn("route53_zone_id", self.main_tf + self.variables_tf)
        for name in ("certificate", "app"):
            record = self.resource("aws_route53_record", name)
            self.assertRegex(record, r"(?m)^  zone_id\s*=\s*aws_route53_zone\.main\[0\]\.zone_id\s*$")

    def test_name_servers_are_an_output(self):
        self.assertRegex(self.outputs_tf, r'output "name_servers".*aws_route53_zone\.main\[0\]\.name_servers')

    def test_tracked_values_serve_the_registered_domain(self):
        self.assertRegex(self.tfvars, r'(?m)^hosted_zone_name\s*=\s*"collabeditor\.com"\s*$')
        self.assertRegex(self.tfvars, r'(?m)^domain_name\s*=\s*"collabeditor\.com"\s*$')


if __name__ == "__main__":
    unittest.main()
