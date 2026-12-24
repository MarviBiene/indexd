# Upgrading the custom indexer

Build the matching web fork first. The custom container workflow exports the
web app and sets the local Go module replacement. A plain upstream Go build
embeds the standard UI. The two main branches are used for production builds.

Before upgrading, stop writers, take a consistent PostgreSQL backup and retain
the prior image and data directory. Test with a restored database offline.
The fork and Foundation each used database version 25 for a different change.
The upgrade checks the stats column type, applies the missing tax migration
on old fork databases, and keeps quarantine state separate from upstream
migration numbers. Rolling back requires restoring the matching database.

## Accounting and repairs

The four contract spending counters only include known operations recorded
after this fix. Historical balances and totals cannot identify past RPCs.
Unclassified resync deltas update the host total only. The Repair panel shows
the same durable counter as Migrated Sectors. A restored shard contributes
once its new location is saved. Partial repairs count and a later migration
of the same shard counts again.

Lost-sector alerts contain host keys. The UI queries current contracts for
those keys, including bad contracts. It offers each match separately when a
host has more than one. A host without a matching contract links to its host
details. These links cannot identify an expired historical contract uniquely.

## Pushover

Use Settings → Pushover in the admin UI. Save the application token and user
key, then use Send test to check delivery even while monitoring is disabled.
Enable notifications and save. Leave either key blank to retain its value.
Remove keys disables delivery and clears both keys. Use the private admin
network or HTTPS. Credentials are stored in plaintext in pushover.json in
the indexd data directory with mode 0600. Protect its backups accordingly.

Set a whole-SC threshold for spendable funds. Zero disables the wallet check.
Two successive low readings one minute apart trigger one notification.
Two recovered readings send an all-clear. Checks pause when the scanned
index differs from the chain tip or the latest block is over three hours old.
Errors and critical dashboard alerts are included. Warnings are optional.
The indexer sends titles and severity, the number of affected hosts for
lost sectors and the balance for wallet notifications. It omits raw alert
data. Active alerts are grouped each minute. Restarts and configuration
changes reset in-memory deduplication. Failed sends retry after 15 minutes
if the condition remains active. Brief alerts between polls may be missed.
This worker cannot detect a stopped indexd process.

The admin API exposes GET and PUT /api/settings/pushover and POST
/api/settings/pushover/test with a JSON body. GET never returns stored keys.
