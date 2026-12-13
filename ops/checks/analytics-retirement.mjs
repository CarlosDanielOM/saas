// Isolated image guard. Check the installed dependency tree and the compiled
// service, including lazy imports in modules a particular fixture never runs.
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

export function checkAnalyticsRetirement(root = '/app') {
    for (const name of ['posthog-node', 'posthog-js', '@posthog/core', '@opentelemetry/exporter-logs-otlp-http']) {
        assert.equal(existsSync(join(root, 'node_modules', name)), false, 'retired dependency '+name);
    }
    const files = readdirSync(join(root,'dist'), {recursive:true}).filter(file => file.endsWith('.js'));
    assert.ok(files.length > 10);
    for (const file of files) {
        const js = readFileSync(join(root, 'dist', file), 'utf8');
        assert.ok(!/posthog|phc_[a-z0-9]{10}|tadd\.domdimabot\.com/i.test(js), 'retired analytics in '+file);
    }
    console.log('Verified retired analytics absent from runtime dependencies and',files.length,'compiled JS files');
}

assert.ok(['cron','api','bot'].includes(process.env.SAAS_TARGET));
checkAnalyticsRetirement();
// Include the matching functional check and its normal fixtures in the isolated mount.
await import('/tmp/saas-fixtures/behavior.mjs');
