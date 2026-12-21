// Optional read-only input for the synthetic generator. Pipe into a PRIVATE file.
// Only collection/index definitions and aggregate sizes. Never read a document.
import { MongoClient } from 'mongodb';
import assert from 'node:assert/strict';

const client = new MongoClient(process.env.MONGO_URI, { serverSelectionTimeoutMS: 4000 });
try {
  const db = client.db('domdimabot');
  const catalog = [];
  for (const { name, type, options } of await db.listCollections().toArray()) {
    assert.equal(type, 'collection');
    assert.deepEqual(options, {});
    assert.match(name, /^[a-zA-Z0-9_.-]+$/);
    const { count, size } = await db.command({ collStats: name });
    const indexes = await db.collection(name).indexes();
    for (const def of indexes) {
      assert.equal(def.v, 2);
      assert(Object.values(def.key).every(d => d === 1 || d === -1));
      assert(Object.keys(def).every(k => ['key', 'name', 'v', 'background', 'unique',
        'sparse', 'expireAfterSeconds', 'partialFilterExpression'].includes(k)));
      delete def.background; // obsolete build hint
    }
    catalog.push({ name, options, count, size, indexes });
  }
  console.log(JSON.stringify(catalog));
} catch (error) {
  console.error('Inventory refused', error.name, error.code);
  process.exitCode = 1;
} finally {
  await client.close();
}
