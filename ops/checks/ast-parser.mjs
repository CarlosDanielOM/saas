// Run with disposable Mongo/Redis and ast-parser-fixtures/test-env.json.
import assert from 'node:assert/strict';

import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import { AstVariablesSchema } from '/app/dist/schemas/ast_variables.schema.js';
import { parse } from '/app/dist/utils/ast_parser/parser.js';
import { parseSpecialCommands } from '/app/dist/handlers/special_parser.handler.js';

assert.ok(['api', 'bot', 'cron'].includes(process.env.SAAS_TARGET), 'check runs in the affected service');
const mongo = await getMongoDBConnection('ast-parser-check');
const redis = await getDragonflyClient('ast-parser-check');
await AstVariablesSchema.createIndexes();
await redis.set('app:twitch:token', 'dummy-app', { EX: 300 });
const users = new Map([['alice', '101'], ['bob', '102']]);
const lookups = [];
const originalFetch = globalThis.fetch;
globalThis.fetch = async (input, options) => {
  const url = new URL(input.url ?? input);
  if (url.origin !== 'https://api.twitch.tv' || url.pathname !== '/helix/users') return originalFetch(input, options);
  const login = url.searchParams.get('login');
  lookups.push(login);
  if (login === 'timeout') return new Promise(() => {});
  if (login === 'unavailable') return Response.json({ error: 'Unavailable' }, { status: 503 });
  const id = users.get(login);
  return Response.json({ data: id ? [{ login, id }] : [] });
};

const channelID = 'ast-parser-fixture';
await redis.hSet(`accounts:twitch:${channelID}:data`, {
  id: channelID, name: 'astparserfixture', plan_tier: 'premium'
});

const context = {
  channelID,
  scopeType: 'command',
  scopeName: 'scope1',
  userPlan: 'premium',
  eventData: {
    chatter_user_id: 'caller-id',
    chatter_user_login: 'caller',
    chatter_user_name: 'Caller'
  }
};
const render = async (source, overrides = {}) =>
  (await parseSpecialCommands(source, { ...context, ...overrides })).parsedText;

await render('%(**score(alice) 11) %(**score(bob) 22) %(**score 3)');
assert.equal(await render('%(**score(alice)) %(**score(bob)) %(**score)'), '11 22 3');
await render('%del(**score(bob))');
assert.equal(await render('^(**score(alice)) ^(**score(bob))'), 'true false');

await render('%(**legacy 8)', { scopeName: 'oldscope' });
assert.equal(await render('%(**legacy)', { scopeName: 'newscope', scopeAliases: ['oldscope'] }), '8');
await render('%del(**legacy)', { scopeName: 'newscope', scopeAliases: ['oldscope'] });
assert.equal(await render('^(**legacy)', { scopeName: 'newscope', scopeAliases: ['oldscope'] }), 'false');

await render('%(##coins 3) %(##coins(caller) 4) %(##coins(alice) 9)');
assert.equal(await render('%(##coins) %(##coins(alice))'), '4 9');

const viewer = (user_id, user_login) => ({ eventData: { user_id, user_login } });
const read = '%(**score) %(##coins)';
const before = lookups.length;
assert.equal(await render(read, viewer('101', 'alice')), '11 9');
users.delete('alice');
users.set('renamed', '101');
assert.equal(await render(read, viewer('101', 'renamed')), '11 9');
assert.equal(lookups.length, before, 'self reads never call Twitch');
assert.equal(await render('%(**score(@Renamed)) %(##coins(renamed))'), '11 9');
assert.deepEqual(lookups.slice(before), ['renamed'], 'one lookup for both stores');
assert.equal(await render('%(**score(alice)) %(##coins(alice))'), ' ');
assert.equal(await render('^(**score(unavailable)) ^(##coins(unavailable))'), 'false false');
await render('%(**score(unavailable) 42) %(##coins(unavailable) 43) %del(**score(unavailable))');
assert.equal(await render(read), '3 4', 'failed lookup never affects the caller');

// Old-format data, including the duplicate login key and unique login index.
await AstVariablesSchema.collection.insertOne({
  channelID, scopeType: 'global', scopeName: 'global', userId: '201', userLogin: 'original',
  variables: { score: '31' }
});
const prefix = 'twitch:' + channelID + ':variable:coins:';
for (const suffix of ['id:201', 'login:original']) await redis.set(prefix + suffix, '32', { EX: 300 });
users.set('moved', '201');
users.set('original', '202');
assert.equal(await render(read, viewer('201', 'moved')), '31 32');
assert.equal(await render(read, viewer('202', 'original')), ' ');
assert.equal(await render('%(**score(original)) %(##coins(original))'), ' ');
await render('%(**score 51) %(##coins 52)', viewer('202', 'original'));
assert.equal(await render('%(**score(original)) %(##coins(original))'), '51 52');
assert.equal(await render('%(**score(moved)) %(##coins(moved))'), '31 32');
assert.equal(await redis.get(prefix + 'login:original'), '32', 'legacy alias is never written');
const ttl = await redis.ttl(prefix + 'id:202');
assert.ok(ttl > 86300 && ttl <= 86400);
await render('%del(**score(moved)) %del(##coins(moved))');
assert.equal(await render(read, viewer('201', 'moved')), ' ');
assert.equal(await render(read, viewer('202', 'original')), '51 52');
assert.equal(await render(read, { eventData: {} }), ' ');
assert.equal(await render('%(**score(renamed)) %(##coins(renamed))', { eventData: {} }), '11 9');
assert.equal(await render('%(**score($(user))) %(##coins($(user)))',
  { eventData: { chatter_user_id: '101', chatter_user_login: 'renamed', chatter_user_name: '小星' } }), '11 9');
const budgetStart = lookups.length;
const loop = Array.from({ length: 28 }, (_, i) => '%(**score(ghost' + i + '))').join('');
assert.equal(await render(loop), '');
assert.equal(lookups.length - budgetStart, 25);
const deadlineStart = Date.now();
assert.equal(await render('^(**score(timeout)) ^(##coins(timeout))'), 'false false');
assert.ok(Date.now() - deadlineStart < 5000);
assert.equal(lookups.filter(login => login === 'timeout').length, 1);
await Promise.all(['one', 'two'].map(name => render('%(**' + name + ' 8)', viewer('909', 'race'))));
assert.equal(await render('%(**one) %(**two)', viewer('909', 'newname')), '8 8');

const { copyAstViewers } = await import('/app/dist/scripts/copy_ast_viewer_variables.script.js');
const db = mongo.connection.db;
const legacy = { channelID, scopeType: 'global', scopeName: 'global', userId: 'login:prior', userLogin: 'prior',
  variables: { score: '63' }, createdAt: new Date('2026-10-12'), updatedAt: new Date('2026-11-03') };
await AstVariablesSchema.collection.insertOne(legacy);
const lookup = async () => [{ login: 'prior', id: '301', created_at: '2025-01-01' }];
assert.equal((await copyAstViewers(db, lookup)).eligible, 0, 'a login alone cannot prove ownership');
await db.collection('follow_relationship_ledgers').insertOne({
  platform: 'twitch', followed_id: channelID, follower_id: '301', follower_login: 'prior',
  status: 'active', followed_at: new Date('2026-01-02'), updated_at: new Date('2026-11-04')
});
const plan = await copyAstViewers(db, lookup);
assert.equal(plan.eligible, 1);
assert.equal(plan.inserted, 0);
assert.equal(await render('%(**score)', viewer('301', 'prior')), '');
await assert.rejects(copyAstViewers(db, lookup, 'wrong'), /Plan changed/);
assert.equal((await copyAstViewers(db, lookup, plan.digest)).inserted, 1);
assert.equal(await render('%(**score)', viewer('301', 'later')), '63');
await render('%(**score 64)', viewer('301', 'later'));
assert.equal((await copyAstViewers(db, lookup)).eligible, 0);
assert.equal(await render('%(**score)', viewer('301', 'later')), '64');
assert.equal((await AstVariablesSchema.collection.findOne({ _id: legacy._id })).variables.score, '63');

{
  const { renderAstSumimetroMessage } = await import('/app/dist/commands/sumimetro_ast_message.js');
  const result = await renderAstSumimetroMessage(read, channelID, 'renamed', 'sumimetro', parseSpecialCommands, '101');
  assert.equal(result.parsedText, '11 9');
  const { renderTimerMessage } = await import('/app/dist/utils/timer_runtime.js');
  const timer = await renderTimerMessage({ channelID, streamerName: 'streamer', timerName: 'scores',
    message: '%(**score(renamed)) %(##coins(renamed))', planTier: 'premium', parse: parseSpecialCommands });
  assert.equal(timer.parsedText, '11 9');
  const { executeWinnerAction } = await import('/app/dist/roulette/actions.js');
  await executeWinnerAction(channelID, { actor: { userId: '101', userLogin: 'alice' }, rouletteId: 'fixture',
    source: '%(**score 12)%(##coins 10)' });
  assert.equal(await render(read, viewer('101', 'renamed')), '12 10');
  const { runGoalAction } = await import('/app/dist/goals/completion.js');
  await db.collection('users').insertOne({ accounts: [{ type: 'twitch', id: channelID }], plan_tier: 'premium' });
  await runGoalAction(channelID, { type: 'ast', text: '%(**score(renamed) 13)%(##coins(renamed) 14)' }, 'goal');
  const { applyChatAnnouncementDomainEvent } = await import('/app/dist/domain_events/chat_announcement_events.js');
  let announcement;
  await applyChatAnnouncementDomainEvent({
    channelID, type: 'channel.subscription.received', metadata: { durableChatHandled: true },
    eventKey: 'fixture', occurredAt: new Date(), payload: { event: { user_id: '101', user_login: 'renamed' } }
  }, {
    getStreamer: async () => ({ chat_enabled: 'true' }),
    getEventsubConfig: async () => ({ enabled: true, message: read }),
    sendMessage: async (_, source, options) => {
      announcement = (await parseSpecialCommands(source, options)).parsedText;
      return { error: false, message: 'fixture' };
    }
  });
  assert.equal(announcement, '13 14');
}

// Separate executions deliberately use the same channel and distinct viewer IDs.
{
  const free = (source, options = {}) => render(source, {
    channelID: 'free', userPlan: 'free', ...viewer('71', 'sam'), ...options
  });
  const second = viewer('72', 'lee');
  const redeem = { scopeType: 'redemption', scopeName: 'Check in' };
  const inc = '*( ^(**checkin) ? %(**checkin *(%(**checkin) + 1)) : %(**checkin 1) )';
  const show = '*(^(**checkin) ? %(**checkin) : 0)';
  assert.equal(await free(show), '0');
  await free(inc, redeem);
  assert.equal(await free(show), '1');
  await free(inc, redeem);
  await free(inc, { ...redeem, ...second });
  assert.equal(await free('%(**checkin)', viewer('71', 'renamed')), '2');
  assert.equal(await free('%(**checkin)', second), '1');
  assert.equal(await free('%(**other 8)^(**other)%(**other)', second), 'false');
  assert.equal(await free('%(**other(bob) 9)^(**other(bob))'), 'false');
  await free('%(**checkin(bob) 7)');
  assert.equal(await free('%(**checkin)', viewer('102', 'bob')), '7');
  await free('%(*a 1)%(*b 2)%(*c[] 3)%(*c[] 4)', redeem);
  assert.equal(await free('%(*a) %(*b) %(*c[1])'), '1 2 4');
  assert.equal(await free('%(*d 7)%(*d[] 8)^(*d)%(*d)'), 'false');
  await free('%(*a 11)%(#d 9)%(##other 10)');
  assert.equal(await free('%(*a) %(#d) %(##other) ^(*d) ^(**other)'), '11 9 10 false false');
  await free('%del(*b)%(*d 8)');
  assert.equal(await free('%(*d) ^(*b)'), '8 false');
  await free('%del(**checkin)%del(**checkin(bob))');
  assert.equal(await free('%(**new 7)^(**new)'), 'false');
  await free('%del(**checkin)', second);
  assert.equal(await free('%(**new 7)%(**new)'), '7');
  assert.equal(await free('%(**other 2)%(**other)', { channelID: 'another' }), '2');

  const { executeAstTimerJob } = await import('/app/dist/utils/ast_timer_runtime.js');
  const { snapshotTimerContext } = await import('/app/dist/utils/ast_parser/timer.js');
  const { createSpecialExecutionContext } = await import('/app/dist/handlers/special_parser.handler.js');
  const scheduled = await createSpecialExecutionContext({ ...context, channelID: 'free', userPlan: 'premium' });
  await redis.hSet('accounts:twitch:free:data', { id: 'free', name: 'free', plan_tier: 'free' });
  await executeAstTimerJob({
    context: snapshotTimerContext(scheduled), body: parse('%(*a 12)%(*extra 1)').ast
  });
  assert.equal(await free('%(*a) ^(*extra)'), '12 false', 'timer uses the current plan');

  const race = { channelID: 'race' };
  await free('%(*a 1)%(*b 2)', race);
  await Promise.all(['x','y','z','w'].map((key,i) =>
    free('%(*' + key + ' 1)%(**' + key + ' 2)', { ...race, ...viewer(String(10+i), key) })));
  const raceDocs = await db.collection('astvariables').find({ channelID: 'race' }).toArray();
  assert.equal(Object.keys(raceDocs.find(d => d.userId === '').variables).length, 3);
  assert.equal(raceDocs.filter(d => d.userId).length, 1);
  await db.collection('astvariables').insertMany(Array.from({ length: 1000 }, (_, i) => ({
    channelID: 'free', userId: String(1000+i), userLogin: 'id:' + (1000+i),
    scopeType: 'global', scopeName: 'global', variables: { new: '1' }
  })));
  const started = Date.now();
  await Promise.all(Array.from({ length: 20 }, (_, i) =>
    free('%(**new 5)', viewer(String(400+i), 'u'+i))));
  assert.equal(await db.collection('astvariables').countDocuments({channelID:'free', 'variables.new':'5'}), 20);
  console.log('20 simultaneous viewer saves in', Date.now() - started, 'ms');

  // A larger channel must be able to update existing records and reject new names.
  await db.collection('astvariables').insertMany(Array.from({ length: 9000 }, (_, i) => ({
    channelID: 'free', userId: String(2000+i), userLogin: 'id:' + (2000+i),
    scopeType: 'global', scopeName: 'global', variables: { new: '1' }
  })));
  const large = Date.now();
  assert.equal(await free('%(**new 6)%(**other 5)%(**new) ^(**other)'), '6 false');
  console.log('10k viewers, one accepted and one rejected save in', Date.now() - large, 'ms');

  const burst = Date.now();
  await Promise.all(Array.from({ length: 50 }, (_, i) =>
    free('%(**new 8)', viewer(String(12000+i), 'burst'+i))));
  assert.equal(await db.collection('astvariables').countDocuments({channelID:'free', 'variables.new':'8'}), 50);
  console.log('10k viewers, 50 concurrent saves in', Date.now() - burst, 'ms');

  for (const userPlan of ['premium', 'pro']) {
    const paid = { channelID: userPlan, userPlan };
    const downgraded = { channelID: userPlan };
    await free('%(*a 1)%(*b 2)%(*c 3)%(*d 4)%(**x 5)%(**y 6)', paid);
    assert.equal(await free('%(*d) %(**y)', downgraded), '4 6');
    await free('%(*a 7)%(**x 8)', downgraded);
    assert.equal(await free('%(*a) %(**x)', downgraded), '1 5');
    await free('%del(*d)%(*a 7)%(**x 8)', downgraded);
    assert.equal(await free('%(*a) %(**x)', downgraded), '7 5');
    await free('%del(**y)%(**x 8)', downgraded);
    assert.equal(await free('%(*a) %(**x)', downgraded), '7 8');
  }
  // A busy viewer lease must not affect channel storage, paid saves, or replace its owner.
  const { saveFreeVariable } = await import('/app/dist/handlers/ast_variable_quota.js');
  const held = Promise.withResolvers();
  const first = saveFreeVariable('batch', true, 'score', () => held.promise);
  const failed = saveFreeVariable('batch', true, 'score', async () => { throw new Error('test failure'); });
  await assert.rejects(failed, /test failure/);
  assert.ok(await redis.get('ast:quota:batch:viewer'), 'a failing writer cannot release another writer’s lease');
  held.resolve(true);
  assert.equal(await first, true);
  assert.equal(await redis.get('ast:quota:batch:viewer'), null);

  const busyKey = 'ast:quota:busy:viewer';
  await redis.set(busyKey, 'held', { EX: 30 });
  const busy = { channelID: 'busy' };
  assert.equal(await free('%(**x 1)%(*a 2)^(**x) %(*a)', busy), 'false 2');
  assert.equal(await free('%(**x 3)%(**x)', { ...busy, userPlan: 'premium' }), '3');
  assert.equal(await redis.get(busyKey), 'held');

  const old = { channelID:'legacy-free' };
  await db.collection('astvariables').insertOne({
    ...old, userId:'71', userLogin:'sam', scopeType:'command', scopeName:'old', variables:{ legacy:'1' }
  });
  assert.equal(await free('%(**new 7)^(**new)', { ...old, ...second }), 'false');
  await free('%del(**legacy)', old);
  assert.equal(await free('%(**new 7)%(**new) ^(**legacy)', old), '7 false');
  await db.collection('astvariables').insertOne({
    ...old, userId: '', userLogin: '', scopeType: 'command', scopeName: 'prior', variables: { a: '1', b: '2', c: '3' }
  });
  assert.equal(await free('%(*d 7)^(*d) %(*a)', old), 'false 1');
  assert.equal(await free('%del(*a)%(*d 7)%(*d) ^(*a)', old), '7 false');
  console.log('PASS Free channel and viewer quotas, redemption, command, deletion, races, legacy and downgrade');
}

for (const source of ['$(user', '%(x', '$(user))', '"unterminated', '%[one,two']) {
  assert.ok(parse(source).error, `${source} must report a parse error`);
}
assert.match(await render('before $(user'), /\[Parse error:.*unclosed/i);

await redis.quit();
console.log(`PASS ${process.env.SAAS_TARGET}: renames, login reuse, selectors, failed lookups, TTL, additive copy and syntax errors`);
process.exit(0);
