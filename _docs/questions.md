# Questions for the user

| # | Question | Default used | Status |
|---|---|---|---|
| Q1 | Hosting for the live URL | AWS, region `ap-southeast-2` (user decision 2026-12-09). Target architecture (ECR + EKS per `_docs/rules.md`, database, ingress, observability) is a proposal pending the user's approval | AWS and region confirmed; architecture pending |
| Q2 | Visual style | `DESIGN.md`, from the frontend design skill (user decision 2026-12-05) | answered |
| Q3 | Cursor identity: a member can pose as another in awareness data. A full fix means the server reads or stamps awareness, which changes the protocol | Server keeps relaying unread; the client validates colours and never lets remote data overwrite your own entry | answered 2026-12-11: editors are trusted (#46) |
| Q5 | Comment authors are written by the client, so a member can post a comment as someone else (same root as Q3: the server never reads Yjs) | Trusted editors; documented in the README limits | answered 2026-12-11: editors are trusted (#46) |
| Q6 | Behind a host's proxy every user shares one address for rate limits. Trusting a forwarding header must match the host chosen in Q1 | `TRUSTED_PROXIES` lists the proxies whose `X-Forwarded-For` is believed; the Helm chart sets the VPC CIDR, elsewhere the header is ignored (#30) | default implemented, live check after the deploy |
| Q4 | The server never decodes Yjs, so an editor can store a malformed update or a bad compaction and break a document for everyone | Keep the plan's design; editors are trusted | answered 2026-12-11: editors are trusted (#46) |
| Q7 | Google Docs-style link sharing. The plan listed public links as out of scope | Allow "anyone with the link" only for signed-in users, as viewer or editor; no anonymous access; restricted stays the default; non-members of a restricted document still get 404 except through a request-access form that reveals nothing about the document | open |
| Q8 | Saved versions cannot be deleted, so a document at 50 versions can save no more. Restoring also stops there, because it first saves the current text. Add `DELETE /api/documents/{id}/versions/{versionId}`? | No new endpoint; the message suggests making a copy, which starts without versions (#33) | answered 2026-12-10: yes, later, as #43; done: delivered as #43 (the owner deletes any version, an editor their own) |
| Q9 | #118: the on-call responder needs recent app logs, but pod logs go to Grafana Cloud Loki (#126), not CloudWatch | The responder queries Loki's `query_range` API with a read-only (`logs:read`) Grafana token in an SSM SecureString; the role gets only `ssm:GetParameter` on that parameter, no CloudWatch Logs grants. Alternative: also ship app logs to CloudWatch Logs and query them with Logs Insights (extra shipper and ingestion cost) | default implemented |
| Q10 | #207: a user with thousands of memberships made every page of their document list read and sort all of them. A membership limit is a product rule; the alternative keeps a copy of `updated_at` on every membership row (no limit, but each keystroke then writes one row per member, which plan.md rules out for `updated_at`) | Limit: a user is a member of at most 1,000 documents they do not own (`MAX_MEMBERSHIPS_PER_USER`); sharing, approving or a transfer past it answers 422. The list query keeps an index plan at any count | default implemented |
| Q11 | #209: when every loaded row of the home page or the trash is removed and more pages remain, what should the page show? | The next page loads by itself in place of the removed rows, with no new text or look; focus stays where the removal put it. Alternative: keep the "Show more" button with a neutral line such as "More documents below" | default implemented |

## Implementation choices made by the team (no answer needed)
- A write with a body that is not JSON gets 415.
- Usernames are not lowercased.
- The session cookie drops `Secure` only when `APP_ENV=development`.
- Rate limits per 15 minutes: login 5 per IP and username, 30 per IP; register 10 per IP. Revisit for E2E (#9) and behind a proxy (#11).
