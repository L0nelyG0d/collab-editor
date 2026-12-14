# Tests for pgbouncer-trivy.rego (#186, #233):
#   scripts/pgbouncer-test.sh policy
# The input is one finding as Trivy passes it to the ignore policy. The clock
# is fixed with `with time.now_ns as`, so the tests do not change on 2027-03-01.
package trivy_test

import data.trivy
import rego.v1

before := time.parse_rfc3339_ns("2027-02-28T23:59:59Z")

after := time.parse_rfc3339_ns("2027-03-01T00:00:00Z")

finding(pkg, id, severity) := {"PkgName": pkg, "VulnerabilityID": id, "Severity": severity}

# A reviewed libpq / postgresql18-client finding is accepted until 2027-03-01.
test_reviewed_client_cve_ignored_before_expiry if {
	trivy.ignore with input as finding("libpq", "CVE-2026-6460", "HIGH") with time.now_ns as before
	trivy.ignore with input as finding("postgresql18-client", "CVE-2026-6460", "HIGH") with time.now_ns as before
}

test_reviewed_client_cve_fails_from_expiry if {
	not trivy.ignore with input as finding("libpq", "CVE-2026-6460", "HIGH") with time.now_ns as after
	not trivy.ignore with input as finding("postgresql18-client", "CVE-2026-6460", "HIGH") with time.now_ns as after
}

# A new CVE in those packages was not reviewed, so it fails the scan.
test_unreviewed_client_cve_fails if {
	not trivy.ignore with input as finding("libpq", "CVE-2099-0001", "HIGH") with time.now_ns as before
	not trivy.ignore with input as finding("postgresql18-client", "CVE-2099-0001", "HIGH") with time.now_ns as before
}

# _docs/rules.md section 4: critical CVEs block, whatever the package or ID.
test_critical_never_ignored if {
	not trivy.ignore with input as finding("libpq", "CVE-2026-6460", "CRITICAL") with time.now_ns as before
	not trivy.ignore with input as finding("postgresql18-client", "CVE-2099-0001", "CRITICAL") with time.now_ns as before
	not trivy.ignore with input as finding("musl", "CVE-2026-107891", "CRITICAL") with time.now_ns as before
}

test_reviewed_id_ignored_before_expiry_only if {
	trivy.ignore with input as finding("musl", "CVE-2026-107891", "HIGH") with time.now_ns as before
	not trivy.ignore with input as finding("musl", "CVE-2026-107891", "HIGH") with time.now_ns as after
}

test_other_finding_fails if {
	not trivy.ignore with input as finding("busybox", "CVE-2099-0002", "HIGH") with time.now_ns as before
}
