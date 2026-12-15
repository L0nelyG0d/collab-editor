"""Mutation check for the TLS path of main.tf (#287).

Each mutation removes or weakens one piece of the HTTPS setup: the 443
listener, the HTTP->HTTPS redirect, the ssl_policy, the ACM certificate and
its DNS validation, or the ALB's 443 ingress. The red-team mutations on PR
#306 go round the redirect (a listener rule on the HTTP listener, a redirect
to another host, path or query), add a weak-policy listener, ignore drift of
the HTTPS listener, or hide the real setting in a comment. The other tests in
this folder run in a child process that reads the mutated main.tf; every
mutation must make them fail. No Terraform, no AWS.
"""

from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

PROD = Path(__file__).resolve().parents[1]
TESTS = Path(__file__).resolve().parent
MAIN_TF = PROD / "main.tf"

VALIDATED_ARN = r"aws_acm_certificate_validation\.app\[0\]\.certificate_arn"
COUNT_ON_DOMAIN = r"(?m)^(  count\s*=\s*)var\.domain_name == null \? 0 : 1$"
END_OF_FILE = r"\Z"
REDIRECT_PORT = r'(?m)^(        )port(\s*)= "443"$'
# Rules are evaluated before the listener's default action, so this one serves
# all HTTP traffic in clear text and the 301 never fires.
HTTP_LISTENER_RULE = """
resource "{kind}" "http_forward" {{
  listener_arn = aws_lb_listener.http.arn
  priority     = 1

  action {{
    type             = "forward"
    target_group_arn = aws_lb_target_group.nginx.arn
  }}

  condition {{
    path_pattern {{
      values = ["/*"]
    }}
  }}
}}
"""
WEAK_LISTENER = """
resource "{kind}" "https_legacy" {{
  count = var.domain_name == null ? 0 : 1

  load_balancer_arn = aws_lb.main.arn
  port              = {port}
  protocol          = "HTTPS"
  ssl_policy        = "ELBSecurityPolicy-2016-08"
  certificate_arn   = aws_acm_certificate_validation.app[0].certificate_arn

  default_action {{
    type             = "forward"
    target_group_arn = aws_lb_target_group.nginx.arn
  }}
}}
"""
SSL_POLICY_LINE = r"(?m)^  ssl_policy\s*=.*$"


def redirect_also_sets(attribute, value):
    return (REDIRECT_PORT, rf'\g<1>{attribute}\g<2>= "{value}"\n\g<1>port\g<2>= "443"')


REDIRECT_TO_FORWARD = (
    r'(?s)type = "redirect"\n\s*redirect \{.*?\n      \}',
    'type             = "forward"\n      target_group_arn = aws_lb_target_group.nginx.arn',
)

# (name, (block type, block name) or None for the whole file, [(pattern, replacement), ...])
MUTATIONS = [
    ("https listener deleted", None,
     [(r'(?ms)^resource "aws_lb_listener" "https" \{\n.*?^\}\n', "")]),
    ("https listener never created", ("aws_lb_listener", "https"), [(COUNT_ON_DOMAIN, r"\g<1>0")]),
    ("https listener on 8443", ("aws_lb_listener", "https"), [(r"(?m)^(  port\s*=\s*)443$", r"\g<1>8443")]),
    ("https listener speaks HTTP", ("aws_lb_listener", "https"),
     [(r'(?m)^(  protocol\s*=\s*)"HTTPS"$', r'\g<1>"HTTP"')]),
    ("ssl_policy removed (AWS default policy)", ("aws_lb_listener", "https"),
     [(r"(?m)^  ssl_policy\s*=.*\n", "")]),
    ("ssl_policy TLS 1.0 (2016-08)", ("aws_lb_listener", "https"),
     [(r'"ELBSecurityPolicy-TLS13-1-2-2021-06"', '"ELBSecurityPolicy-2016-08"')]),
    ("ssl_policy TLS 1.1", ("aws_lb_listener", "https"),
     [(r'"ELBSecurityPolicy-TLS13-1-2-2021-06"', '"ELBSecurityPolicy-TLS-1-1-2017-01"')]),
    ("ssl_policy TLS13 family but TLS 1.0 minimum", ("aws_lb_listener", "https"),
     [(r'"ELBSecurityPolicy-TLS13-1-2-2021-06"', '"ELBSecurityPolicy-TLS13-1-0-2021-06"')]),
    ("ssl_policy TLS 1.2 without TLS 1.3", ("aws_lb_listener", "https"),
     [(r'"ELBSecurityPolicy-TLS13-1-2-2021-06"', '"ELBSecurityPolicy-TLS-1-2-2017-01"')]),
    ("https listener uses the unvalidated certificate", ("aws_lb_listener", "https"),
     [(VALIDATED_ARN, "aws_acm_certificate.app[0].arn")]),
    ("https listener answers a fixed response", ("aws_lb_listener", "https"),
     [(r'type\s*=\s*"forward"', 'type             = "fixed-response"')]),
    ("http redirect turned into a forward", ("aws_lb_listener", "http"), [REDIRECT_TO_FORWARD]),
    ("http redirect is 302", ("aws_lb_listener", "http"), [(r'"HTTP_301"', '"HTTP_302"')]),
    ("http redirect to HTTP", ("aws_lb_listener", "http"),
     [(r'(?m)^(\s+protocol\s*=\s*)"HTTPS"$', r'\g<1>"HTTP"')]),
    ("http redirect to port 80", ("aws_lb_listener", "http"), [(r'(port\s*=\s*)"443"', r'\g<1>"80"')]),
    ("http redirect never rendered", ("aws_lb_listener", "http"),
     [(r"var\.domain_name == null \? \[\] : \[1\]", "[]")]),
    ("http forward also with a domain", ("aws_lb_listener", "http"),
     [(r"var\.domain_name == null \? \[1\] : \[\]", "[1]")]),
    ("certificate deleted", None,
     [(r'(?ms)^resource "aws_acm_certificate" "app" \{\n.*?^\}\n', "")]),
    ("certificate never created", ("aws_acm_certificate", "app"), [(COUNT_ON_DOMAIN, r"\g<1>0")]),
    ("certificate without SANs", ("aws_acm_certificate", "app"),
     [(r"(?m)^  subject_alternative_names\s*=.*\n", "")]),
    ("certificate misses obs.", ("aws_acm_certificate", "app"),
     [(r'\["\*\.\$\{var\.domain_name\}"\]', '["api.${var.domain_name}", "dev.${var.domain_name}"]')]),
    ("certificate validated by email", ("aws_acm_certificate", "app"), [(r'"DNS"', '"EMAIL"')]),
    ("certificate validation deleted", None,
     [(r'(?ms)^resource "aws_acm_certificate_validation" "app" \{\n.*?^\}\n', "")]),
    ("certificate validation never created", ("aws_acm_certificate_validation", "app"),
     [(COUNT_ON_DOMAIN, r"\g<1>0")]),
    ("certificate validation waits for no record", ("aws_acm_certificate_validation", "app"),
     [(r"(?m)^(  validation_record_fqdns\s*=\s*).*$", r"\g<1>[]")]),
    ("ALB security group without 443", ("aws_security_group", "alb"),
     [(r"(?ms)^  ingress \{\n    from_port   = 443\n.*?^  \}\n\n", "")]),
    # Red-team findings on PR #306.
    ("listener rule forwards HTTP before the 301", None,
     [(END_OF_FILE, HTTP_LISTENER_RULE.format(kind="aws_lb_listener_rule"))]),
    ("listener rule (aws_alb alias) forwards HTTP before the 301", None,
     [(END_OF_FILE, HTTP_LISTENER_RULE.format(kind="aws_alb_listener_rule"))]),
    ("http redirect to another host", ("aws_lb_listener", "http"),
     [redirect_also_sets("host", "evil.example.org")]),
    ("http redirect to a fixed path", ("aws_lb_listener", "http"), [redirect_also_sets("path", "/")]),
    ("http redirect with a fixed query", ("aws_lb_listener", "http"),
     [redirect_also_sets("query", "next=https://evil.example.org")]),
    ("second HTTPS listener with a TLS 1.0 policy on 8443", None,
     [(END_OF_FILE, WEAK_LISTENER.format(kind="aws_lb_listener", port=8443))]),
    ("second HTTPS listener with a TLS 1.0 policy on 443", None,
     [(END_OF_FILE, WEAK_LISTENER.format(kind="aws_lb_listener", port=443))]),
    ("second HTTPS listener (aws_alb alias) with a TLS 1.0 policy", None,
     [(END_OF_FILE, WEAK_LISTENER.format(kind="aws_alb_listener", port=8443))]),
    ("https listener ignores drift of ssl_policy", ("aws_lb_listener", "https"),
     [(r"\}\Z", "\n  lifecycle {\n    ignore_changes = [ssl_policy]\n  }\n}")]),
    ("https listener ignores all drift", ("aws_lb_listener", "https"),
     [(r"\}\Z", "\n  lifecycle {\n    ignore_changes = all\n  }\n}")]),
    ("ssl_policy only inside a block comment", ("aws_lb_listener", "https"),
     [(SSL_POLICY_LINE, '  /*\n  ssl_policy        = "ELBSecurityPolicy-TLS13-1-2-2021-06"\n  */')]),
    ("https listener only inside a block comment", None,
     [(r'(?ms)^(resource "aws_lb_listener" "https" \{\n.*?^\}\n)', "/*\n\\g<1>*/\n")]),
    ("http redirect only inside a block comment", ("aws_lb_listener", "http"),
     [(r'(?ms)^(  dynamic "default_action" \{\n    for_each = var\.domain_name == null \? \[\] : \[1\]\n.*?^  \}\n)',
       "  /*\n\\g<1>  */\n")]),
    ("ALB 443 ingress only inside a block comment", ("aws_security_group", "alb"),
     [(r"(?ms)^(  ingress \{\n    from_port   = 443\n.*?^  \}\n)", "  /*\n\\g<1>  */\n")]),
]


def mutate(text, target, edits):
    """Apply edits to one resource block (or the whole file); each must match once."""
    start, end = 0, len(text)
    if target:
        block = re.search(
            rf'^resource "{target[0]}" "{target[1]}" \{{\n.*?^\}}',
            text,
            re.MULTILINE | re.DOTALL,
        )
        if block is None:
            raise AssertionError(f"Missing resource {target[0]}.{target[1]}")
        start, end = block.span()
    part = text[start:end]
    for pattern, replacement in edits:
        part, count = re.subn(pattern, replacement, part)
        if count != 1:
            raise AssertionError(f"{pattern!r} matched {count} times, expected 1")
    return text[:start] + part + text[end:]


def other_tests(suite):
    for item in suite:
        if isinstance(item, unittest.TestSuite):
            yield from other_tests(item)
        elif type(item).__module__ != Path(__file__).stem:
            yield item


def run_suite(main_tf=None):
    """Run the other tests in a child process; main_tf replaces main.tf's text."""
    with tempfile.TemporaryDirectory() as tmp:
        args = [sys.executable, __file__]
        if main_tf is not None:
            path = Path(tmp) / "main.tf"
            path.write_text(main_tf)
            args.append(str(path))
        return subprocess.run(args, capture_output=True, text=True, check=False)


class TlsMutationTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.main_tf = MAIN_TF.read_text()

    def test_unmutated_suite_passes(self):
        run = run_suite()
        self.assertEqual(run.returncode, 0, run.stderr[-3000:])

    def test_every_tls_mutation_fails_the_suite(self):
        for name, target, edits in MUTATIONS:
            with self.subTest(mutation=name):
                mutated = mutate(self.main_tf, target, edits)
                self.assertNotEqual(mutated, self.main_tf)
                run = run_suite(mutated)
                self.assertNotEqual(
                    run.returncode, 0, f"mutation survived: {name} (the suite stayed green)"
                )
                self.assertIn("FAILED", run.stderr, run.stderr[-3000:])


def child(main_tf_path):
    """Child process: run every other test here, main.tf read from main_tf_path."""
    from unittest import mock

    read_text = Path.read_text
    replacement = Path(main_tf_path).read_text() if main_tf_path else None

    def fake_read_text(self, *args, **kwargs):
        if replacement is not None and self.resolve() == MAIN_TF:
            return replacement
        return read_text(self, *args, **kwargs)

    suite = unittest.TestSuite(
        other_tests(unittest.defaultTestLoader.discover(str(TESTS), top_level_dir=str(TESTS)))
    )
    with mock.patch.object(Path, "read_text", fake_read_text):
        result = unittest.TextTestRunner(verbosity=0).run(suite)
    return 0 if result.wasSuccessful() and result.testsRun > 0 else 1


if __name__ == "__main__":
    sys.exit(child(sys.argv[1] if len(sys.argv) > 1 else None))
