// Run the candidate's compiled integration tests against a private database in saas-ops.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
assert.equal(process.env.MONGO_URI, 'mongodb://mongo:27017/saas_ops_dimafx_test');
execFileSync(process.execPath, ['--experimental-test-module-mocks', '--test', '/app/dist/server/services/dimafx-money.integration.js'], {
  env: { PATH: process.env.PATH, NODE_ENV: 'test', SECRET_KEY: 'a'.repeat(32),
    DIMAFX_TEST_MONGO_URI: 'mongodb://mongo:27017/saas_ops_dimafx_money' },
  stdio: 'inherit', timeout: 90000,
});
