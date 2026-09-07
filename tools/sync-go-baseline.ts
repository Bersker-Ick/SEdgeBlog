/** Copy the synthetic Node schema into the Go build; never opens a live DB. */
import { readFile, writeFile, mkdir } from 'node:fs/promises';
const source = 'tests/fixtures/migration/node-baseline';
const target = 'apps/core-go/internal/database';
await mkdir(target, { recursive: true });
await writeFile(`${target}/schema.sql`, await readFile(`${source}/schema.sql`));
const seeds = JSON.parse(await readFile(`${source}/production-default-seeds.json`, 'utf8'));
// A fresh installation has no storage account. The Node compatibility default
// names the original installation's public OSS bucket; never seed that account
// into a new Go installation. Existing databases keep their recorded strategy.
delete seeds.storage_policies;
delete seeds.storage_policy_revisions;
seeds.storage_policy_state = [{ id: 1, default_policy_id: null }];
await writeFile(`${target}/seeds.json`, JSON.stringify(seeds, null, 2) + '\n');
await writeFile(`${target}/schema-model.json`, await readFile(`${source}/database.json`));
