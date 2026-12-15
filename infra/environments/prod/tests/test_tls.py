"""Check the production TLS path without AWS access (#287).

HTTPS listener (443, TLS 1.3/1.2 policy, validated certificate), the HTTP
listener's 301 to HTTPS, the ACM certificate for the apex and api., dev., obs.
(#289) with its DNS validation, and 443 open on the ALB. test_tls_mutations.py
proves that removing or weakening any of these fails this folder's tests.
"""

from pathlib import Path
import re
import unittest

PROD = Path(__file__).resolve().parents[1]
DOMAIN_ONLY = r"var\.domain_name == null \? 0 : 1"
# ELB policies named TLS13-1-2-* or TLS13-1-3-* offer TLS 1.3 and accept
# nothing older than TLS 1.2. TLS13-1-0/1-1 and every pre-TLS13 policy fail.
TLS12_OR_13_POLICY = r"ELBSecurityPolicy-TLS13-1-[23]-[A-Za-z0-9-]+"


class TlsTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.main_tf = (PROD / "main.tf").read_text()

    def resource(self, resource_type, name):
        block = re.search(
            rf'^resource "{resource_type}" "{name}" \{{\n(.*?)^\}}',
            self.main_tf,
            re.MULTILINE | re.DOTALL,
        )
        self.assertIsNotNone(block, f"Missing resource {resource_type}.{name}")
        return block[1]

    def default_actions(self, listener):
        """The listener's dynamic default_action blocks as (for_each, content)."""
        self.assertNotRegex(listener, r"(?m)^  default_action \{")
        return re.findall(
            r'(?ms)^  dynamic "default_action" \{\n    for_each = (.*?)\n(.*?)^  \}',
            listener,
        )

    def test_https_listener_serves_tls_with_the_validated_certificate(self):
        listener = self.resource("aws_lb_listener", "https")
        self.assertRegex(listener, rf"(?m)^  count\s*=\s*{DOMAIN_ONLY}\s*$")
        self.assertRegex(listener, r"(?m)^  load_balancer_arn\s*=\s*aws_lb\.main\.arn\s*$")
        self.assertRegex(listener, r"(?m)^  port\s*=\s*443\s*$")
        self.assertRegex(listener, r'(?m)^  protocol\s*=\s*"HTTPS"\s*$')
        self.assertRegex(
            listener,
            r"(?m)^  certificate_arn\s*=\s*aws_acm_certificate_validation\.app\[0\]\.certificate_arn\s*$",
        )
        action = re.search(r"(?ms)^  default_action \{\n(.*?)^  \}", listener)
        self.assertIsNotNone(action, "The HTTPS listener needs a default_action")
        self.assertRegex(action[1], r'(?m)^    type\s*=\s*"forward"\s*$')
        self.assertRegex(
            action[1], r"(?m)^    target_group_arn\s*=\s*aws_lb_target_group\.nginx\.arn\s*$"
        )

    def test_ssl_policy_allows_only_tls_1_2_and_1_3(self):
        listener = self.resource("aws_lb_listener", "https")
        policy = re.findall(r'(?m)^  ssl_policy\s*=\s*"([^"]*)"\s*$', listener)
        self.assertEqual(len(policy), 1, "Pin ssl_policy explicitly instead of relying on the AWS default")
        self.assertRegex(policy[0], rf"^{TLS12_OR_13_POLICY}$")

    def test_http_listener_redirects_to_https_when_a_domain_is_set(self):
        listener = self.resource("aws_lb_listener", "http")
        self.assertRegex(listener, r"(?m)^  port\s*=\s*80\s*$")
        self.assertRegex(listener, r'(?m)^  protocol\s*=\s*"HTTP"\s*$')
        actions = self.default_actions(listener)
        self.assertEqual(len(actions), 2, "Expected one forward (no domain) and one redirect")
        by_type = {}
        for for_each, content in actions:
            kind = re.search(r'(?m)^      type\s*=\s*"([^"]+)"', content)
            self.assertIsNotNone(kind, "default_action without a type")
            by_type[kind[1]] = (for_each.strip(), content)
        self.assertEqual(set(by_type), {"forward", "redirect"})
        # Plain HTTP forwarding only without a domain (testing, P-03).
        self.assertEqual(by_type["forward"][0], "var.domain_name == null ? [1] : []")
        for_each, redirect = by_type["redirect"]
        self.assertEqual(for_each, "var.domain_name == null ? [] : [1]")
        self.assertRegex(redirect, r'(?m)^        port\s*=\s*"443"\s*$')
        self.assertRegex(redirect, r'(?m)^        protocol\s*=\s*"HTTPS"\s*$')
        self.assertRegex(redirect, r'(?m)^        status_code\s*=\s*"HTTP_301"\s*$')

    def test_certificate_covers_the_apex_and_every_subdomain(self):
        cert = self.resource("aws_acm_certificate", "app")
        self.assertRegex(cert, rf"(?m)^  count\s*=\s*{DOMAIN_ONLY}\s*$")
        self.assertRegex(cert, r'(?m)^  validation_method\s*=\s*"DNS"\s*$')
        names = re.findall(r"(?m)^  domain_name\s*=\s*var\.domain_name\s*$", cert)
        self.assertEqual(len(names), 1, "The certificate's domain_name must be the apex")
        sans = re.search(r"(?m)^  subject_alternative_names\s*=\s*\[(.*)\]\s*$", cert)
        self.assertIsNotNone(sans, "The certificate needs subject_alternative_names")
        sans = set(re.findall(r'"([^"]+)"', sans[1]))
        subdomains = re.search(r"(?m)^  subdomains\s*=\s*\[(.*)\]\s*$", self.main_tf)
        self.assertIsNotNone(subdomains, "Missing local.subdomains")
        hosts = re.findall(r'"([^"]+)"', subdomains[1])
        self.assertEqual(sorted(hosts), ["api", "dev", "obs"])
        for host in hosts:
            with self.subTest(host=host):
                self.assertTrue(
                    {f"{host}.${{var.domain_name}}", "*.${var.domain_name}"} & sans,
                    f"{host}. is not on the certificate",
                )

    def test_certificate_waits_for_its_dns_validation_records(self):
        validation = self.resource("aws_acm_certificate_validation", "app")
        self.assertRegex(validation, rf"(?m)^  count\s*=\s*{DOMAIN_ONLY}\s*$")
        self.assertRegex(
            validation, r"(?m)^  certificate_arn\s*=\s*aws_acm_certificate\.app\[0\]\.arn\s*$"
        )
        self.assertRegex(
            validation,
            r"(?m)^  validation_record_fqdns\s*=\s*"
            r"\[for record in aws_route53_record\.certificate : record\.fqdn\]\s*$",
        )

    def test_alb_accepts_https(self):
        group = self.resource("aws_security_group", "alb")
        ingress = re.findall(r"(?ms)^  ingress \{\n(.*?)^  \}", group)
        https = [
            rule
            for rule in ingress
            if re.search(r"(?m)^    from_port\s*=\s*443\s*$", rule)
            and re.search(r"(?m)^    to_port\s*=\s*443\s*$", rule)
            and re.search(r'(?m)^    protocol\s*=\s*"tcp"\s*$', rule)
            and re.search(r'(?m)^    cidr_blocks\s*=\s*\["0\.0\.0\.0/0"\]\s*$', rule)
        ]
        self.assertEqual(len(https), 1, "The ALB security group must allow 443 from anywhere")
        self.assertRegex(
            self.resource("aws_lb", "main"),
            r"(?m)^  security_groups\s*=\s*\[aws_security_group\.alb\.id\]\s*$",
        )


if __name__ == "__main__":
    unittest.main()
