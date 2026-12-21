#!/usr/bin/env node
// Start the maintenance receiver. Not wired into Compose, NPM or saas-ops: see ../README.md.
import { configFromEnv, startReceiver } from '../src/receiver.mjs';

const receiver = await startReceiver(configFromEnv()).catch((error) => {
    console.error(`maintenance receiver refused to start: ${error.message}`);
    process.exit(1);
});
console.log(`maintenance receiver listening on ${receiver.address.address}:${receiver.address.port}`);
for (const signal of ['SIGTERM', 'SIGINT']) {
    process.once(signal, () => {
        void receiver.close().then(() => process.exit(0), () => process.exit(1));
    });
}
