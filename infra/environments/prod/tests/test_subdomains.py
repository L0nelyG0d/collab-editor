"""Check the wildcard certificate and the api., dev., obs. records without AWS access (#289)."""

from pathlib import Path
import re
import unittest

PROD = Path(__file__).resolve().parents[1]
SUBDOMAINS = ("api", "dev", "obs")


class SubdomainsTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.main_tf = (PROD / "main.tf").read_text()
        cls.outputs_tf = (PROD / "outputs.tf").read_text()
        cls.dashboard_tf = (PROD / "red_dashboard.tf").read_text()
        cls.values_prod = (
            PROD.parents[2] / "deploy" / "helm" / "collab-editor" / "values-prod.yaml"
        ).read_text()

    def block(self, text, kind, *labels):
        head = " ".join(f'"{label}"' for label in labels)
        found = re.search(
            rf"^{kind} {head} \{{\n(.*?)^\}}", text, re.MULTILINE | re.DOTALL
        )
        self.assertIsNotNone(found, f"Missing {kind} {head}")
        return found[1]

    def test_certificate_covers_the_apex_and_every_subdomain(self):
        cert = self.block(self.main_tf, "resource", "aws_acm_certificate", "app")
        self.assertRegex(cert, r"(?m)^  domain_name\s*=\s*var\.domain_name\s*$")
        self.assertRegex(
            cert,
            r'(?m)^  subject_alternative_names\s*=\s*\["\*\.\$\{var\.domain_name\}"\]\s*$',
        )
        self.assertRegex(cert, r'validation_method\s*=\s*"DNS"')

    def test_validation_records_are_deduplicated(self):
        # Apex and wildcard share one CNAME: one record per domain without "*.",
        # keyed like the existing record (no state move).
        self.assertRegex(
            self.main_tf,
            r'trimprefix\(option\.domain_name, "\*\."\) => \{[^}]*\}\.\.\.',
        )
        record = self.block(self.main_tf, "resource", "aws_route53_record", "certificate")
        self.assertRegex(record, r"(?m)^  for_each\s*=\s*local\.certificate_validation\s*$")
        self.assertRegex(record, r"(?m)^  name\s*=\s*each\.value\[0\]\.name\s*$")
        self.assertRegex(record, r"(?m)^  records\s*=\s*\[each\.value\[0\]\.record\]\s*$")
        # Two different records for one key would otherwise be dropped silently.
        self.assertRegex(record, r"condition\s*=\s*length\(distinct\(each\.value\)\)\s*==\s*1")
        self.assertNotRegex(record, r"option\.domain_name\s*=>")

    def test_listener_waits_for_validation(self):
        listener = self.block(self.main_tf, "resource", "aws_lb_listener", "https")
        self.assertRegex(
            listener,
            r"certificate_arn\s*=\s*aws_acm_certificate_validation\.app\[0\]\.certificate_arn",
        )

    def test_three_subdomains_alias_the_alb(self):
        self.assertRegex(
            self.main_tf, r'(?m)^  subdomains\s*=\s*\["api", "dev", "obs"\]\s*$'
        )
        record = self.block(self.main_tf, "resource", "aws_route53_record", "subdomain")
        self.assertRegex(record, r"toset\(local\.subdomains\)")
        self.assertRegex(record, r'(?m)^  name\s*=\s*"\$\{each\.key\}\.\$\{var\.domain_name\}"\s*$')
        self.assertRegex(record, r'(?m)^  type\s*=\s*"A"\s*$')
        self.assertRegex(record, r"(?m)^  zone_id\s*=\s*aws_route53_zone\.main\[0\]\.zone_id\s*$")
        self.assertRegex(record, r"name\s*=\s*aws_lb\.main\.dns_name")
        self.assertRegex(record, r"zone_id\s*=\s*aws_lb\.main\.zone_id")
        self.assertRegex(self.outputs_tf, r'output "subdomain_urls"')

    def test_obs_redirect_matches_the_dashboard(self):
        output = self.block(self.dashboard_tf, "output", "red_dashboard_url")
        self.assertIn(
            "console.aws.amazon.com/cloudwatch/home?region=${var.aws_region}"
            "#dashboards/dashboard/${aws_cloudwatch_dashboard.red.dashboard_name}",
            output,
        )
        dashboard = self.block(self.dashboard_tf, "resource", "aws_cloudwatch_dashboard", "red")
        self.assertRegex(dashboard, r'dashboard_name\s*=\s*"\$\{local\.name\}-red"')
        # local.name is collab-editor-prod in ap-southeast-2.
        self.assertIn(
            "redirectURL: https://ap-southeast-2.console.aws.amazon.com/cloudwatch/home"
            "?region=ap-southeast-2#dashboards/dashboard/collab-editor-prod-red",
            self.values_prod,
        )


if __name__ == "__main__":
    unittest.main()
