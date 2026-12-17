# Backup and restore drill

Course requirement §3.6: automated daily backups and a verified restore drill. Issue #343.

**Result (2026-12-17): passed.** The production database was restored to a new, separate instance. Every row count and all 24 documents matched production. Production was only read.

| Measure | Result |
|---|---|
| Time to a usable database (RTO, database only) | **11 min 39 s** from the request to `available` |
| Time to verified data | **12 min 1 s** |
| Possible data loss (RPO) | **8 min 5 s** between the newest restore point and the request |
| Documents with identical content | **24 of 24** |
| Extra cost | about one cent |

## Backups in place

| Setting | Value | Source |
|---|---|---|
| Automated backup | daily, window 15:00-16:00 UTC | `infra/environments/prod/main.tf` |
| Retention | 1 day: the AWS Free Plan refuses more | same file, comment at `backup_retention_period` |
| Point-in-time restore | any second of the last 24 hours, up to a few minutes ago | checked live |
| Daily snapshots seen on 17 December | 15, 16 and 17 December, each at 15:14 UTC | checked live |
| Encryption | on, also for the restored copy | checked live |
| Deletion protection and final snapshot | on for production | `infra/environments/prod/main.tf` |

## Timeline

All times are UTC on 2026-12-17.

| Time | Step |
|---|---|
| 17:17:59 | Restore point: the newest one AWS offered |
| 17:26:04 | Restore requested |
| 17:26:58 | Production rows counted and document fingerprints taken, read-only |
| 17:30:51 | AWS: data restored |
| 17:37:43 | Instance `available` after its first backup |
| 17:37:51 | First query on the restored database |
| 17:38:05 | Comparison finished, no difference |
| 17:38:30 | Temporary instance deletion requested |
| 17:40:12 | Temporary instance gone |

## What was compared

| Check | Production | Restored |
|---|---:|---:|
| Users | 37 | 37 |
| Documents | 24 | 24 |
| Document members | 6 | 6 |
| Saved edits (`doc_updates`) | 464 | 464 |
| Named versions | 0 | 0 |
| Schema version | 6 | 6 |
| Newest document change | 16:56:15 | 16:56:15 |

- **Content:** for each document, the MD5 of its title, snapshot and every saved edit in order, plus its sequence numbers. All 24 rows were identical. The largest document has 127 saved edits and 11,728 bytes. No title or text was printed.
- **A fair comparison:** nobody changed a document between the restore point and the count, so both sides had to match exactly.
- **Really two databases:** the two connections reported different server addresses and start times.
- **Left out:** short-lived tables (rate limits, jobs, join pins).

Raw counts and times: [backup/restore-drill-2026-12-17.txt](backup/restore-drill-2026-12-17.txt).

## How to repeat it

This creates a paid resource: get the owner's approval first. The target name must never be `collab-editor-prod`.

```sh
export AWS_PROFILE=collab AWS_REGION=ap-southeast-2
SRC=collab-editor-prod
DRILL=collab-editor-restore-drill

# 1. Newest restore point and the network settings of production
POINT=$(aws rds describe-db-instances --db-instance-identifier $SRC \
  --query 'DBInstances[0].LatestRestorableTime' --output text)
SG=$(aws rds describe-db-instances --db-instance-identifier $SRC \
  --query 'DBInstances[0].VpcSecurityGroups[0].VpcSecurityGroupId' --output text)

# 2. Restore to a NEW private instance
aws rds restore-db-instance-to-point-in-time \
  --source-db-instance-identifier $SRC --target-db-instance-identifier $DRILL \
  --restore-time "$POINT" --db-instance-class db.t4g.micro \
  --db-subnet-group-name $SRC --vpc-security-group-ids "$SG" \
  --no-publicly-accessible --no-multi-az --no-deletion-protection
aws rds wait db-instance-available --db-instance-identifier $DRILL

# 3. Compare (see below), then delete ONLY the drill instance.
#    Delete it even if the comparison fails: it costs money while it exists.
aws rds delete-db-instance --db-instance-identifier $DRILL \
  --skip-final-snapshot --delete-automated-backups
aws rds wait db-instance-deleted --db-instance-identifier $DRILL
```

For step 3 a temporary `postgres:16-alpine` pod ran `psql` in `collab-prod`, because the database accepts connections only from the cluster. It took `DATABASE_URL` from the existing Secret and had `default_transaction_read_only=on`. For the copy, only the host in the URL changes: a restored instance keeps the same users and passwords. The pod was deleted afterwards.

The content check, run on both sides with `psql -v restore_point="$POINT"` and compared with `diff`. A document edited after the restore point shows up as a difference:

```sql
select md5(d.id::text), md5(d.title), md5(coalesce(d.snapshot, ''::bytea)), d.snapshot_seq, d.last_seq,
       (select count(*) from doc_updates u where u.doc_id = d.id),
       (select md5(string_agg(md5(u.data), '' order by u.seq)) from doc_updates u where u.doc_id = d.id)
from documents d
where d.updated_at <= :'restore_point'
order by 1;
```

## In a real data loss

This is an owner decision: see [RUNBOOKS.md](RUNBOOKS.md). Start within 24 hours, because older restore points are gone. The switch in steps 4 and 5 has not been tested.

1. Stop writes and deploys.
2. Restore to a new instance with steps 1 and 2 above, but with two changes: set `POINT` to a UTC time just **before** the loss (the newest point already contains the damage), and use `--deletion-protection`. Do not run the delete step.
3. Check the data. Edits made after the chosen time are not in the copy.
4. Point the runtime secret in Secrets Manager at the new instance. Terraform sets that value (`infra/environments/prod/main.tf`), so change the host there too. Dev has its own URL on the same instance and needs the same change. Every production deploy rebuilds the cluster Secret from it: if only the cluster Secret is changed, the next deploy goes back to the damaged database.
5. Deploy, then run `kubectl -n collab-prod rollout restart deployment/collab-editor`: a changed Secret alone does not restart the pods. Check that the new instance receives the connections, then check login and editing.

Never overwrite or delete the damaged instance first.

## Limits

- **Switching the app was not tested.** The real recovery time is longer than 12 minutes: add noticing the loss, the decision and the switch.
- **Only one day of history.** Damage found after more than 24 hours cannot be undone. Longer retention needs a paid AWS plan.
- **Backups are in the same AWS account and region.** Losing the account would lose both.
- **The data set is small.** A larger database may take longer.
