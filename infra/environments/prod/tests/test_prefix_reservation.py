"""Check that the node subnets keep room for VPC CNI prefixes (#254), without AWS access.

With prefix delegation every node needs whole, aligned /28 blocks. The two
public /24 subnets also hold the ALB, the EKS control-plane interfaces and
every node's own address; each single address inside a /28 makes that block
unusable for a prefix. A subnet CIDR reservation of type "prefix" keeps
single addresses out of part of each subnet.
"""

from pathlib import Path
import re
import unittest

PROD = Path(__file__).resolve().parents[1]


class PrefixReservationTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.autoscaling_tf = (PROD / "autoscaling.tf").read_text()

    def block(self, kind, *labels):
        head = " ".join(f'"{label}"' for label in labels)
        found = re.search(
            rf"^{kind} {head} \{{\n(.*?)^\}}", self.autoscaling_tf, re.MULTILINE | re.DOTALL
        )
        self.assertIsNotNone(found, f"autoscaling.tf has no {kind} {head} (#254)")
        return found[1]

    def test_each_public_subnet_reserves_its_upper_half_for_prefixes(self):
        reservation = self.block("resource", "aws_ec2_subnet_cidr_reservation", "prefix")
        self.assertRegex(reservation, r"(?m)^  count\s*=\s*length\(aws_subnet\.public\)\s*$")
        self.assertRegex(reservation, r'(?m)^  reservation_type\s*=\s*"prefix"\s*$')
        self.assertRegex(
            reservation, r"(?m)^  subnet_id\s*=\s*aws_subnet\.public\[count\.index\]\.id\s*$"
        )
        self.assertRegex(
            reservation,
            r"(?m)^  cidr_block\s*=\s*cidrsubnet\(aws_subnet\.public\[count\.index\]\.cidr_block, 1, 1\)\s*$",
        )

    def test_reservation_exists_before_prefix_delegation_is_switched_on(self):
        vpc_cni = self.block("resource", "aws_eks_addon", "vpc_cni")
        self.assertRegex(
            vpc_cni,
            r"depends_on\s*=\s*\[[^\]]*aws_ec2_subnet_cidr_reservation\.prefix",
            "The vpc-cni add-on (prefix delegation) must wait for the reservation (#254).",
        )


if __name__ == "__main__":
    unittest.main()
