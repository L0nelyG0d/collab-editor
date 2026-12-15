"""Check the order of the node roll in _docs/deploy.md, "Node autoscaling" (#251).

The roll that gives the node the higher pod limit must not drain the only node
before the new node's allocatable memory is checked: a gate (PodDisruptionBudgets
that allow no eviction) goes up before the roll and comes down only after the
check, and the Cluster Autoscaler is installed only after the roll.
"""

from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[4]


class NodeRollRunbookTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        deploy = (ROOT / "_docs" / "deploy.md").read_text()
        section = re.search(
            r"^## Node autoscaling\n(.*?)^## ", deploy, re.MULTILINE | re.DOTALL
        )
        assert section, "_docs/deploy.md has no '## Node autoscaling' section"
        apply = re.search(
            r"^### Apply \(owner\)\n(.*?)^### ", section[1], re.MULTILINE | re.DOTALL
        )
        assert apply, "'Node autoscaling' has no '### Apply (owner)' part"
        cls.apply = apply[1]

    def first(self, needle):
        at = self.apply.find(needle)
        self.assertNotEqual(at, -1, f"Apply (owner) never mentions {needle!r}")
        return at

    def test_gate_goes_up_before_the_roll(self):
        self.assertLess(
            self.first("name: node-roll-gate"),
            self.first("aws eks update-nodegroup-version"),
            "The no-eviction gate must be in place before the node roll starts (#251).",
        )
        self.assertTrue("maxUnavailable: 0" in self.apply, "The gate must allow no eviction.")

    def test_new_node_is_checked_before_the_gate_comes_down(self):
        roll = self.first("aws eks update-nodegroup-version")
        check = self.apply.find('kubectl describe node "$NEW"', roll)
        self.assertNotEqual(check, -1, "No check of the new node after the roll (#251).")
        self.assertLess(
            check,
            self.first("kubectl delete pdb -A -l collab-editor/node-roll-gate"),
            "The new node's allocatable memory must be checked before the old node may be drained (#251).",
        )

    def test_nothing_drains_or_terminates_a_node_before_the_check(self):
        check = self.first('kubectl describe node "$NEW"')
        for needle in ("kubectl drain", "terminate-instance-in-auto-scaling-group"):
            at = self.apply.find(needle)
            if at != -1:
                self.assertGreater(
                    at, check, f"{needle!r} comes before the new node is checked (#251)."
                )

    def test_autoscaler_is_installed_after_the_roll(self):
        self.assertGreater(
            self.first("kubectl apply -f deploy/k8s/cluster-autoscaler.yaml"),
            self.first("kubectl delete pdb -A -l collab-editor/node-roll-gate"),
            "Install the Cluster Autoscaler after the roll: it may remove the new, still empty node while the gate holds.",
        )

    def test_expected_reservations_are_stated(self):
        # kube-reserved memory = 11 MiB x max pods + 255 MiB: 376Mi for the
        # ENI-based 11 pods of a t3.small, 1465Mi if it followed 110 pods.
        for value in ("376Mi", "1465Mi"):
            self.assertTrue(
                value in self.apply, f"Apply (owner) must state the expected {value} (#251)."
            )


if __name__ == "__main__":
    unittest.main()
