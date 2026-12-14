# Trivy policy for the pinned PgBouncer image (deploy/helm/pgbouncer,
# .github/workflows/pgbouncer.yml, #186). Every other HIGH or CRITICAL
# finding with a fix fails the scan, as for the app image. Each entry says
# why the finding does not reach this deployment; remove it when the digest
# is bumped to an image with the fix. Tests: pgbouncer-trivy_test.rego
# (scripts/pgbouncer-test.sh policy).
#
# Reviewed 2026-12-14 against edoburu/pgbouncer v1.26.1-p0 (Trivy 0.77.0,
# DB of 2026-12-14). Nothing here is ignored from 2027-03-01, so a digest that
# still has these findings fails the scan and is looked at again. A CRITICAL
# finding is never ignored (_docs/rules.md section 4), even for a listed ID.
package trivy

import rego.v1

default ignore := false

expires := time.parse_rfc3339_ns("2027-03-01T00:00:00Z")

# libpq and postgresql18-client 18.6-r0, all HIGH, fixed in 18.7-r0: the
# image bundles them, but PgBouncer does not load them (ldd /usr/bin/pgbouncer
# and /proc/1/maps: only musl, libevent, libssl and libcrypto). The chart runs
# no psql, pg_dump or other client program; the troubleshooting steps in
# _docs/deploy.md run psql by hand against the pod's own PgBouncer. Most are
# PostgreSQL server CVEs that Alpine also lists against the client packages.
# Only these IDs, and only in these two packages: a new CVE there fails.
client_packages := {"libpq", "postgresql18-client"}

client_cves := {
	"CVE-2026-6460",
	"CVE-2026-6467",
	"CVE-2026-14661",
	"CVE-2026-18447",
	"CVE-2026-116304",
	"CVE-2026-116306",
	"CVE-2026-116307",
	"CVE-2026-116309",
	"CVE-2026-116313",
	"CVE-2026-116314",
	"CVE-2026-116315",
	"CVE-2026-116316",
	"CVE-2026-116317",
	"CVE-2026-116318",
	"CVE-2026-116319",
	"CVE-2026-116320",
	"CVE-2026-116323",
	"CVE-2026-116325",
	"CVE-2026-116326",
	"CVE-2026-116328",
	"CVE-2026-116329",
	"CVE-2026-116330",
	"CVE-2026-116331",
	"CVE-2026-116332",
	"CVE-2026-116335",
	"CVE-2026-116336",
	"CVE-2026-120139",
	"CVE-2026-120141",
	"CVE-2026-120142",
	"CVE-2026-120143",
	"CVE-2026-120144",
	"CVE-2026-120145",
	"CVE-2026-120147",
	"CVE-2026-120148",
	"CVE-2026-120149",
	"CVE-2026-120150",
	"CVE-2026-120151",
	"CVE-2026-120153",
}

ignore if {
	input.PkgName in client_packages
	input.VulnerabilityID in client_cves
	input.Severity != "CRITICAL"
	time.now_ns() < expires
}

reviewed := {
	# OpenSSL QUIC denial of service: PgBouncer speaks TLS over TCP only and
	# imports none of libssl's QUIC methods.
	"CVE-2026-107494",
	"CVE-2026-124709",
	# BusyBox httpd document root: the image's BusyBox has no httpd applet
	# (start.sh uses sh, awk, sed).
	"CVE-2026-140044",
	# musl regcomp overflow on a crafted pattern: PgBouncer itself imports
	# regcomp/regexec (scanelf -s), but compiles only patterns from its own
	# config, which start.sh writes from fixed text and checked values;
	# start.sh's awk compiles only its fixed patterns. No client or server
	# message becomes a pattern.
	"CVE-2026-107891",
	# zlib gzwrite (gz_vacate): PgBouncer does not link zlib and writes no
	# gzip files.
	"CVE-2026-85091",
}

ignore if {
	input.VulnerabilityID in reviewed
	input.Severity != "CRITICAL"
	time.now_ns() < expires
}
