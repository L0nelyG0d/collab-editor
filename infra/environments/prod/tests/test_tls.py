"""Check the production TLS path without AWS access (#287).

HTTPS listener (443, TLS 1.3/1.2 policy, validated certificate), the HTTP
listener's 301 to HTTPS, the ACM certificate for the apex and api., dev., obs.
(#289) with its DNS validation, and 443 open on the ALB. The ALB has exactly
these two listeners, no listener rule bypasses the redirect, and the redirect
keeps the request's host, path and query. Comments are stripped from the .tf
files first, so a setting kept only in a comment does not count.
test_tls_mutations.py proves that removing or weakening any of these fails
this folder's tests.
"""

from pathlib import Path
import re
import unittest

PROD = Path(__file__).resolve().parents[1]
DOMAIN_ONLY = r"var\.domain_name == null \? 0 : 1"
# ELB policies named TLS13-1-2-* or TLS13-1-3-* offer TLS 1.3 and accept
# nothing older than TLS 1.2. TLS13-1-0/1-1 and every pre-TLS13 policy fail.
TLS12_OR_13_POLICY = r"ELBSecurityPolicy-TLS13-1-[23]-[A-Za-z0-9-]+"
# aws_alb_listener and aws_alb_listener_rule are aliases of the aws_lb_ types.
RESOURCE_HEAD = r'(?m)^\s*resource\s+"?(aws_a?lb_listener(?:_rule)?)"?\s+"?([\w-]+)"?\s*\{'
# A redirect may only use the AWS defaults for host, path and query (the
# request's own), so it cannot send clients to another site or page.
REDIRECT = {"port": '"443"', "protocol": '"HTTPS"', "status_code": '"HTTP_301"'}
REDIRECT_DEFAULTS = {"host": '"#{host}"', "path": '"/#{path}"', "query": '"#{query}"'}
HEREDOC = re.compile(r"<<-?([A-Za-z_][A-Za-z0-9_-]*)\n")


def strip_comments(text):
    """Drop #, // and /* */ comments outside strings and heredocs.

    Keeps every newline (a block comment keeps the ones inside it) and strips
    trailing blanks, so the fmt layout the tests anchor on stays as it was.
    Strings may hold ${...} or %{...} templates with strings of their own.
    """
    out, i, stack = [], 0, []  # stack: '"' inside a string, "{" inside a template
    while i < len(text):
        if stack and stack[-1] == '"':
            if text.startswith(("$${", "%%{"), i):
                step = 3
            elif text[i] == "\\":
                step = 2
            elif text.startswith(("${", "%{"), i):
                stack.append("{")
                step = 2
            else:
                if text[i] == '"':
                    stack.pop()
                step = 1
            out.append(text[i:i + step])
            i += step
            continue
        heredoc = HEREDOC.match(text, i)
        if heredoc:
            end = re.compile(rf"(?m)^[ \t]*{re.escape(heredoc[1])}[ \t]*$").search(text, heredoc.end())
            stop = end.end() if end else len(text)
            out.append(text[i:stop])
            i = stop
        elif text.startswith(("#", "//"), i):
            newline = text.find("\n", i)
            i = len(text) if newline < 0 else newline
        elif text.startswith("/*", i):
            close = text.find("*/", i + 2)
            stop = len(text) if close < 0 else close + 2
            out.append("\n" * text.count("\n", i, stop))
            i = stop
        else:
            char = text[i]
            if char == '"':
                stack.append('"')
            elif char == "{" and stack:
                stack.append("{")
            elif char == "}" and stack:
                stack.pop()
            out.append(char)
            i += 1
    return "\n".join(line.rstrip() for line in "".join(out).split("\n"))


class TlsTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.main_tf = strip_comments((PROD / "main.tf").read_text())
        cls.all_tf = {
            path.name: cls.main_tf if path.name == "main.tf" else strip_comments(path.read_text())
            for path in sorted(PROD.glob("*.tf"))
        }

    def resources(self, pattern):
        """(type, name, file) of every resource whose type matches pattern."""
        return [
            (kind, name, file)
            for file, text in self.all_tf.items()
            for kind, name in re.findall(RESOURCE_HEAD, text)
            if re.fullmatch(pattern, kind)
        ]

    def test_comments_are_stripped_outside_strings(self):
        text = (
            'a = "#{host}" # gone\n'
            'b = "postgres://x" // gone\n'
            '/* gone\n gone */c = "${f("#")}" /* gone */\n'
            "d = <<EOT\n# kept\nEOT\n"
        )
        self.assertEqual(
            strip_comments(text),
            'a = "#{host}"\nb = "postgres://x"\n\nc = "${f("#")}"\nd = <<EOT\n# kept\nEOT\n',
        )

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
        # Drift of the policy, certificate or action in AWS must be corrected.
        self.assertNotRegex(listener, r"\bignore_changes\b", "No ignore_changes on the HTTPS listener")

    def test_alb_has_only_the_http_and_https_listeners(self):
        listeners = [(kind, name) for kind, name, _ in self.resources("aws_a?lb_listener")]
        self.assertEqual(
            sorted(listeners),
            [("aws_lb_listener", "http"), ("aws_lb_listener", "https")],
            "Every listener on the ALB is pinned here; a new one needs its own TLS checks",
        )

    def test_no_listener_rule_bypasses_the_redirect(self):
        # Rules run before the default action: one on the HTTP listener would
        # serve plain HTTP and the 301 would never fire. Rules may only sit on
        # the HTTPS listener, referenced directly.
        for kind, name, file in self.resources("aws_a?lb_listener_rule"):
            with self.subTest(rule=f"{kind}.{name}", file=file):
                rule = re.search(
                    rf'(?ms)^resource "{kind}" "{name}" \{{\n(.*?)^\}}', self.all_tf[file]
                )
                self.assertIsNotNone(rule, f"{kind}.{name} is not in terraform fmt layout")
                self.assertRegex(
                    rule[1], r"(?m)^  listener_arn\s*=\s*aws_lb_listener\.https\[0\]\.arn$"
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
        blocks = re.findall(r'(?m)^\s*(?:dynamic\s+"redirect"|redirect)\s*\{', redirect)
        self.assertEqual(len(blocks), 1, "Expected exactly one redirect block")
        body = re.search(r"(?ms)^      redirect \{\n(.*?)^      \}", redirect)
        self.assertIsNotNone(body, "The redirect action needs a redirect block")
        settings = {}
        for line in filter(None, body[1].split("\n")):
            setting = re.fullmatch(r"        (\w+)\s*=\s*(.+)", line)
            self.assertIsNotNone(setting, f"Unexpected line in the redirect block: {line!r}")
            settings[setting[1]] = setting[2]
        # host, path and query only with the request's own value (open redirect).
        expected = dict(REDIRECT)
        expected.update({key: REDIRECT_DEFAULTS[key] for key in settings if key in REDIRECT_DEFAULTS})
        self.assertEqual(settings, expected)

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
