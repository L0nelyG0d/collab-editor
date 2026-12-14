# Trivy policy for the pinned PgBouncer image (deploy/helm/pgbouncer,
# .github/workflows/pgbouncer.yml, #186). Every other HIGH or CRITICAL
# finding with a fix fails the scan, as for the app image. Each entry says
# why the finding does not reach this deployment; remove it when the digest
# is bumped to an image with the fix.
package trivy

import rego.v1

default ignore := false

# Bundled in the image but not loaded by PgBouncer, which links only
# libevent, libssl, libcrypto and musl (ldd /usr/bin/pgbouncer). The chart
# runs no psql; the troubleshooting steps in _docs/deploy.md run it by hand
# against the pod's own PgBouncer. Most of these are PostgreSQL server CVEs
# that Alpine also lists against the client package.
unused_packages := {"libpq", "postgresql18-client"}

ignore if input.PkgName in unused_packages

# Reviewed 2026-12-14 against edoburu/pgbouncer v1.26.1-p0. They stop being
# ignored on 2027-03-01, so a digest that still has them fails the scan and is
# looked at again.
reviewed := {
	# OpenSSL QUIC denial of service: PgBouncer speaks TLS over TCP only.
	"CVE-2026-107494",
	"CVE-2026-124709",
	# BusyBox httpd document root: no httpd runs (start.sh uses sh, awk, sed).
	"CVE-2026-140044",
	# musl regcomp overflow on a crafted pattern: the only regular expressions
	# are start.sh's fixed awk patterns.
	"CVE-2026-107891",
	# zlib gzwrite (gz_vacate): PgBouncer does not link zlib and writes no
	# gzip files.
	"CVE-2026-85091",
}

ignore if {
	input.VulnerabilityID in reviewed
	time.now_ns() < time.parse_rfc3339_ns("2027-03-01T00:00:00Z")
}
