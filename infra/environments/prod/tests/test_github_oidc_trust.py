"""Check the GitHub OIDC trust of the prod deploy role without AWS access (#296).

The prod role must be assumable only by the job that uses the "production"
environment, runs on refs/heads/main and comes from deploy.yml on main. The
environment's own settings (deployment branches, reviewers) are GitHub's and
can drift, so AWS checks the ref and the workflow too. Any change that widens
this trust fails here.
"""

from pathlib import Path
import re
import unittest

PROD = Path(__file__).resolve().parents[1]
OIDC_HOST = "token.actions.githubusercontent.com"
REPO = "L0nelyG0d/collab-editor"
# Immutable subject (owner@owner_id/repo@repo_id): a re-created repository
# with the same name gets other ids and cannot assume the role.
SUBJECT_PREFIX = "repo:L0nelyG0d@161339364/collab-editor@1485008150"
MAIN = "refs/heads/main"


class GithubOidcTrustTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.oidc_tf = (PROD / "oidc.tf").read_text()
        cls.variables_tf = (PROD / "variables.tf").read_text()

    def default(self, name):
        found = re.search(
            rf'^variable "{name}" \{{\n(?:(?!^\}}).)*?^  default\s*=\s*"([^"]*)"',
            self.variables_tf,
            re.MULTILINE | re.DOTALL,
        )
        self.assertIsNotNone(found, f"variable {name} needs a string default")
        return found[1]

    def expand(self, value):
        return re.sub(r"\$\{var\.(\w+)\}", lambda m: self.default(m[1]), value)

    def trust_claims(self, env):
        """Claims the trust policy of env requires, as written in oidc.tf.

        An entry is either a map of claims or a bare string, which is the
        subject alone.
        """
        found = re.search(rf"(?m)^\s*{env}\s*=\s*(.*)$", self.oidc_tf)
        self.assertIsNotNone(found, f"no {env} entry in the GitHub trust of oidc.tf")
        rest = self.oidc_tf[found.start(1):]
        if rest.startswith('"'):
            return {"sub": self.expand(re.match(r'"([^"]*)"', rest)[1])}
        self.assertTrue(rest.startswith("{"), f"{env} trust is neither a string nor a map")
        body = re.match(r"\{(.*?)^\s*\}", rest, re.MULTILINE | re.DOTALL)
        self.assertIsNotNone(body, f"unterminated {env} claim map")
        claims = {}
        for line in body[1].splitlines():
            line = line.split("#", 1)[0].strip()
            if not line:
                continue
            pair = re.fullmatch(r'(\w+)\s*=\s*"([^"]*)"', line)
            self.assertIsNotNone(pair, f"{env} claim is not a plain string: {line}")
            claims[pair[1]] = self.expand(pair[2])
        return claims

    def test_subject_prefix_pins_the_repository_ids(self):
        self.assertEqual(self.default("github_oidc_subject_prefix"), SUBJECT_PREFIX)

    def test_prod_requires_the_production_environment(self):
        self.assertEqual(
            self.trust_claims("prod").get("sub"),
            f"{SUBJECT_PREFIX}:environment:production",
        )

    def test_prod_requires_main(self):
        self.assertEqual(
            self.trust_claims("prod").get("ref"),
            MAIN,
            "the prod role must require the token claim ref = refs/heads/main",
        )

    def test_prod_requires_deploy_yml_on_main(self):
        self.assertEqual(
            self.trust_claims("prod").get("job_workflow_ref"),
            f"{REPO}/.github/workflows/deploy.yml@{MAIN}",
            "the prod role must require the token claim "
            "job_workflow_ref = <repo>/.github/workflows/deploy.yml@refs/heads/main",
        )

    def test_prod_claims_are_exactly_these(self):
        # A new claim narrows the trust, but must be added here on purpose.
        self.assertEqual(
            self.trust_claims("prod"),
            {
                "sub": f"{SUBJECT_PREFIX}:environment:production",
                "ref": MAIN,
                "job_workflow_ref": f"{REPO}/.github/workflows/deploy.yml@{MAIN}",
            },
        )

    def test_dev_trust_is_unchanged(self):
        self.assertEqual(self.trust_claims("dev"), {"sub": f"{SUBJECT_PREFIX}:ref:{MAIN}"})

    def test_conditions_are_exact_matches(self):
        # StringEquals only: no wildcard operator, no negation, no "any value".
        self.assertRegex(self.oidc_tf, r"\bStringEquals\s*=")
        self.assertNotRegex(
            self.oidc_tf,
            r"String(Not)?Like|StringNotEquals|ForAnyValue|ForAllValues|\bNull\s*=",
        )
        for env in ("dev", "prod"):
            for claim, value in self.trust_claims(env).items():
                self.assertNotRegex(value, r"[*?]", f"{env} {claim} has a wildcard")
        self.assertIn(f'"{OIDC_HOST}:aud" = "sts.amazonaws.com"', self.oidc_tf)

    def test_one_allow_statement_for_the_github_provider(self):
        self.assertEqual(len(re.findall(r"\bStatement\s*=", self.oidc_tf)), 3)  # trust + 2 role policies
        trust = self.oidc_tf[self.oidc_tf.index("github_trust"):self.oidc_tf.index('resource "aws_iam_role"')]
        self.assertEqual(len(re.findall(r"\bEffect\s*=", trust)), 1)
        self.assertRegex(trust, r'Effect\s*=\s*"Allow"')
        self.assertRegex(trust, r"Federated\s*=\s*aws_iam_openid_connect_provider\.github\.arn")
        self.assertRegex(trust, r'Action\s*=\s*"sts:AssumeRoleWithWebIdentity"')

    def test_roles_use_their_trust(self):
        for role, env in (("github_deploy", "prod"), ("github_deploy_dev", "dev")):
            block = re.search(
                rf'^resource "aws_iam_role" "{role}" \{{\n(.*?)^\}}',
                self.oidc_tf,
                re.MULTILINE | re.DOTALL,
            )
            self.assertIsNotNone(block, f"missing aws_iam_role.{role}")
            self.assertRegex(
                block[1],
                rf'(?m)^  assume_role_policy\s*=\s*local\.github_trust\["{env}"\]\s*$',
            )


if __name__ == "__main__":
    unittest.main()
