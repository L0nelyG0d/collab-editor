# Public DNS (#11). Tracked on purpose and loaded by every plan/apply here.
# Bought at Porkbun on 2026-12-14; .com allowed by the instructor.
#
# Step 1 (done 2026-12-14, delegated the same day): hosted_zone_name creates the Route 53 zone. Copy the name_servers
#         output into Porkbun (Domain Management, Authoritative Nameservers).
# Step 2: once `dig NS collabeditor.com` shows those servers, set domain_name
#         to add the certificate, the HTTPS listener and the A record.

hosted_zone_name = "collabeditor.com"
domain_name      = "collabeditor.com"
