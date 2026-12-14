# Reclassify local subscription error logs

This opt-in operator command corrects old `ops_error_logs.error_type` values for local 403 responses with a saved top-level `SUBSCRIPTION_NOT_FOUND` or `SUBSCRIPTION_INVALID` code. It does not alter subscriptions, charges, or response bodies. It requires PostgreSQL 16+ and uses the same database configuration as Sub2API without running migrations.

1. Deploy and validate the new source classification first. Select an inclusive/exclusive RFC3339 window, with both bounds in UTC. Start with a restricted working directory and `umask 077`.
2. Run the default read-only preview; inspect counts and the exact candidate IDs/codes. If there are more than 500 candidates, split the time window without gaps or overlap and preview each portion. Do not add records to the manifest by hand.
3. With approval for the exact manifest, execute `apply`. Retain the manifest and the reported committed count in the restricted operations record. Re-run preview in the same window and verify that affected records filter under Balance/Subscription. A stale or partly applied manifest fails without changing rows.
4. If rollback is needed, use the same command and manifest but choose `rollback`. Only use a manifest whose apply was confirmed committed. Verify the restored classifications afterward.

```sh
umask 077
FROM=2026-01-01T00:00:00Z
BEFORE=2026-02-01T00:00:00Z
reclassify-subscription-error-logs --from "$FROM" --before "$BEFORE" > approved-window.json
reclassify-subscription-error-logs --mode apply --from "$FROM" --before "$BEFORE" --manifest approved-window.json
# Only if rolling back a confirmed apply:
reclassify-subscription-error-logs --mode rollback --from "$FROM" --before "$BEFORE" --manifest approved-window.json
```

Eligibility is based on structured data only: a local business-limited request, HTTP 403, generic type, no upstream evidence, and an allowlisted top-level code. The command uses bounded statements, verifies candidates again under row locks, and changes one column in a transaction. Do not copy response bodies, user data, or credentials into manifests, shell output, or general documentation.
