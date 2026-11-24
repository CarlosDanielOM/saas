// Runs against task-owned databases and mocked external providers only.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import Users from '/app/dist/schemas/users.schema.js';
import { getChannelTtsSettings, upsertChannelTtsSettings } from '/app/dist/schemas/channel_tts_settings.schema.js';
import { trackTtsUsage, calculateTtsUsage } from '/app/dist/utils/tts_usage.js';
await getMongoDBConnection('KokoroCheck');
const redis = await getDragonflyClient('KokoroCheck');
const channel = '99118801';
const customer = '11111111-1111-4111-8111-111111111111';
const credits = async balance => {
  await redis.del([`twitch:${channel}:ai:exhaust`,`${channel}:ai:exhaust`]);
  return redis.set(`twitch:${channel}:ai:credits`, JSON.stringify({
  version: 3, used: 0, limit: 10000, balance, available: true, status: balance > 0 ? 'available' : 'exhausted'
}), { EX: 300 });
};
await Users.create({ name: 'existing', accounts: [{type:'twitch',id:channel,name:'existing'}] });
// Every channel without settings gets the Standard voice, male, whatever the old signup marker says.
const defaults = await getChannelTtsSettings(channel);
assert.deepEqual([defaults.provider, defaults.voices.gender, defaults.voices.en, defaults.voices.es], ['kokoro', 'male', 'am_michael', 'em_alex']);
const newChannel = '99118802';
await Users.create({ name: 'new', tts_default_provider: 'kokoro', accounts: [{type:'twitch',id:newChannel,name:'new'}] });
assert.equal((await getChannelTtsSettings(newChannel)).provider, 'kokoro', 'new user defaults to the Standard voice');
for (const [provider, expected] of [['piper', 'kokoro'], ['fish', 'fish'], ['kokoro', 'kokoro']]) {
  await upsertChannelTtsSettings(newChannel, { provider });
  assert.equal((await getChannelTtsSettings(newChannel)).provider, expected, `a saved ${provider} reads as ${expected}`);
}
await redis.hSet(`accounts:twitch:${channel}:data`, { id:channel,name:'existing',polar_sh_customer_id:customer,plan_tier:'free' });
await credits(10000);
const usage = await trackTtsUsage({ channelID:channel,streamer:{polar_sh_customer_id:customer},provider:'kokoro',characters:16,
  text:'0123456789abcdef',usage:{entryId:'kokoro-test-debit'} });
assert.equal(usage.creditsConsumed,2);
assert.equal(JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance,9998);
assert.equal(await redis.hGet(`${channel}:tts:usage`,'kokoro_credits'),'2');
await credits(0);
// The Standard voice keeps charging past zero (Piper's old rule); a legacy `piper` line is billed as Standard.
const overdraft=await trackTtsUsage({channelID:channel,streamer:{polar_sh_customer_id:customer},provider:'kokoro',characters:51,text:'a'.repeat(51),
  providerCost:{backend:'kokoro-82m/self-hosted',bytes:51},usage:{entryId:'standard-overdraft-test'}});
assert.equal(overdraft.creditsConsumed,4);
assert.equal(JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance,-4);
assert.equal(await redis.exists(`twitch:${channel}:ai:exhaust`),1);
assert.equal(await redis.exists(`${channel}:ai:exhaust`),1);
await trackTtsUsage({channelID:channel,streamer:{polar_sh_customer_id:customer},provider:'kokoro',characters:51,text:'a'.repeat(51),
  providerCost:{backend:'kokoro-82m/self-hosted',bytes:51},usage:{entryId:'standard-overdraft-test'}});
assert.equal(JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance,-4,'durable billing deduplicates the same Standard event');
assert.equal((await trackTtsUsage({channelID:channel,streamer:{polar_sh_customer_id:customer},provider:'piper',characters:16,text:'0123456789abcdef',
  usage:{entryId:'legacy-piper-line'}})).creditsConsumed,2,'legacy piper is billed at the Standard rate');
await credits(10000);
for (const [characters,cost] of [[1,1],[15,1],[16,2],[30,2],[31,3],[45,3],[46,4]]) {
  assert.equal(calculateTtsUsage('kokoro',characters).creditsConsumed,cost);
}
fs.mkdirSync('/dimasite/src/app/models',{recursive:true});
fs.copyFileSync('/tmp/saas-fixtures/tts-settings.model.ts','/dimasite/src/app/models/tts-settings.model.ts');
const unitFiles = ['server/services/tts/kokoro_tts.test.js','server/services/tts/fish_tts_backend.test.js',
  'utils/tts_usage.test.js','utils/ai_credit_status.test.js','utils/polarsh_accounting.test.js','utils/ast_parser/tts_settings.test.js','handlers/tts_credit_fallback.test.js',
  'handlers/tts_queue_credits.test.js','utils/tts/expressive_tts_tags.test.js'];
// Direct test-file execution also emits individual subtest results on Node 26.
for (const file of unitFiles) execFileSync(process.execPath,['--experimental-test-module-mocks','--test','--test-force-exit',`/app/dist/${file}`],{
  stdio:'inherit',timeout:60000,env:{...process.env,NODE_OPTIONS:''}
});
if (process.env.SAAS_TARGET !== 'api') {
  // The bot posts AST speech to the API: the Standard tier, a named Standard voice, the legacy names and AI Voices.
  await upsertChannelTtsSettings(channel, {provider:'fish',voices:{gender:'female',override:null,cloneDefault:'gojo'}});
  const {queueDefaultTts}=await import('/app/dist/utils/tts/queue_default_tts.util.js');
  const last=()=>fs.readFileSync('/tmp/saas-fixtures/calls.jsonl','utf8').trim().split('\n').filter(Boolean).map(JSON.parse).filter(call=>call.speech).at(-1).speech;
  assert.equal((await queueDefaultTts({channelID:channel,rawMessage:'Hello',source:'ast',emoteNames:[]})).error,false);
  assert.deepEqual([last().provider,last().mode],['fish','clone'],'$(tts) keeps the default tier');
  assert.equal((await queueDefaultTts({channelID:channel,rawMessage:'Hola',source:'ast',preferredMode:'kokoro',cloneName:'em_alex',emoteNames:[]})).error,false);
  assert.deepEqual([last().provider,last().voice],['kokoro','em_alex']);
  assert.equal((await queueDefaultTts({channelID:channel,rawMessage:'Standard',source:'ast',preferredMode:'speak',emoteNames:[]})).error,false);
  assert.deepEqual([last().provider,last().voice],['kokoro',undefined],'$(tts.standard)/$(tts.speak)/$(tts.piper): the channel Standard voice');
  const {registerTtsFunctions}=await import('/app/dist/utils/ast_parser/functions/tts.functions.js');
  const {getFunctionHandler,createExecutionContext}=await import('/app/dist/utils/ast_parser/evaluator.js');
  registerTtsFunctions();
  const run=(name,args)=>getFunctionHandler(name)(args,createExecutionContext({broadcasterId:channel,userId:channel,userLogin:'existing'}));
  for (const [name,args,provider,voice,cloneName] of [['tts.standard',['Hi'],'kokoro',undefined,undefined],['tts.standard',['bf_emma','Hi'],'kokoro','bf_emma',undefined],
    ['tts.speak',['Hi'],'kokoro',undefined,undefined],['tts.piper',['Hi'],'kokoro',undefined,undefined],['tts.kokoro',['ef_dora','Hola'],'kokoro','ef_dora',undefined],
    ['tts.ai',['gojo','rules'],'fish',undefined,undefined],['tts.ai',['voice:toji_fushiguro','Hi'],'fish',undefined,'toji_fushiguro'],
    ['tts.clone',['gojo','Hi'],'fish',undefined,'gojo'],['tts.fish',['gojo','Hi'],'fish',undefined,'gojo']]) {
    assert.equal(await run(name,args),'',name);
    assert.deepEqual([last().provider,last().voice,last().cloneName],[provider,voice,cloneName],name);
  }
  const posts=fs.readFileSync('/tmp/saas-fixtures/calls.jsonl','utf8').trim().split('\n').length;
  assert.equal(await run('tts.quality',['Hola']),'Las voces de Calidad llegarán pronto.','the channel language (Spanish by default)');
  assert.equal(fs.readFileSync('/tmp/saas-fixtures/calls.jsonl','utf8').trim().split('\n').length,posts,'tts.quality queues nothing');
}
if (process.env.SAAS_TARGET === 'api') {
  const token='kokoro-fixture';
  await redis.hSet(`token:${token}`,{id:channel,login:'existing',display_name:'Existing'});
  const request=async(path,method='GET',body)=>{
    const response=await fetch('http://127.0.0.1:3000'+path,{method,headers:{Authorization:`Bearer ${token}`,'Content-Type':'application/json'},
      ...(body?{body:JSON.stringify(body)}:{})});
    return {status:response.status,body:await response.json()};
  };
  let response=await request(`/speech/settings/${channel}`);
  assert.equal(response.status,200);
  assert.equal(response.body.data.kokoroVoices.length,54);
  const settings=response.body.data.settings;
  settings.provider='kokoro';settings.voices.gender='female';
  assert.equal((await request(`/speech/settings/${channel}`,'PUT',settings)).status,200);
  assert.equal((await request(`/speech/settings/${channel}`)).body.data.settings.provider,'kokoro');
  assert.equal((await request(`/speech/settings/${channel}`,'PUT',{...settings,voices:{...settings.voices,override:'gojo'}})).status,400);
  assert.equal((await request(`/speech/${channel}`,'POST',{provider:'kokoro',voice:'invalid',text:'Hello'})).status,400);
  assert.equal((await request(`/speech/${channel}`,'POST',{provider:'kokoro',text:' '})).status,400);
  const ws=new WebSocket('ws://127.0.0.1:3000/socket.io/?EIO=4&transport=websocket');
  const messages=[];
  ws.addEventListener('message',event=>{
    const m=String(event.data);
    if(m==='2')ws.send('3');
    else if(m.startsWith('0'))ws.send(`40/speech/${channel},`);
    else messages.push(m);
  });
  const wait=async prefix=>{
    const deadline=Date.now()+15000;
    while(Date.now()<deadline){
      const i=messages.findIndex(m=>m.startsWith(prefix));
      if(i>=0)return messages.splice(i,1)[0];
      await new Promise(r=>setTimeout(r,10));
    }
    throw Error('socket timeout '+prefix);
  };
  await wait(`40/speech/${channel},`);
  ws.send(`42/speech/${channel},${JSON.stringify(['speech-overlay-ready'])}`);
  await new Promise(r=>setTimeout(r,100));
  const calls=()=>fs.existsSync('/tmp/saas-fixtures/calls.jsonl')?fs.readFileSync('/tmp/saas-fixtures/calls.jsonl','utf8').trim().split('\n').filter(Boolean).map(JSON.parse):[];
  for(const scenario of ['success','unicode','exhausted','fallback']){
    await credits(scenario==='exhausted'?0:10000);
    fs.writeFileSync('/tmp/saas-fixtures/state.json',JSON.stringify({selfHosted:scenario==='fallback'?'busy':undefined}));
    const before=calls().filter(x=>x.kokoro||x.selfHosted).length;
    response=await request(`/speech/${channel}`,'POST',{provider:'kokoro',voice:'af_heart',text:scenario==='unicode'?'😀'.repeat(15):'0123456789abcdef',language:'en'});
    assert.equal(response.status,200,JSON.stringify(response));
    const line=await wait(`42/speech/${channel},["speech",`);
    const [,payload]=JSON.parse(line.slice(`42/speech/${channel},`.length));
    assert.equal(payload.mimeType,'audio/mpeg');
    const audio=await fetch(payload.audioUrl.replace('https://api.domdimabot.com','http://127.0.0.1:3000'));
    assert.equal(audio.status,200);assert.ok((await audio.arrayBuffer()).byteLength>44);
    const newCalls=calls().filter(x=>x.kokoro||x.selfHosted).slice(before);
    assert.deepEqual(newCalls.map(x=>x.selfHosted?'self-hosted':'openrouter'),scenario==='fallback'?['self-hosted','openrouter']:['self-hosted'],scenario);
    if(scenario==='fallback')assert.deepEqual(newCalls[1].kokoro.provider,{only:['deepinfra'],order:['deepinfra'],allow_fallbacks:false});
    assert.equal(newCalls.at(-1).selfHosted?.voice??newCalls.at(-1).kokoro.voice,'af_heart');
    const balance=JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance;
    assert.equal(balance,scenario==='unicode'?9999:scenario==='exhausted'?-2:9998,'one Standard charge per line, also below zero');
    ws.send(`42/speech/${channel},${JSON.stringify(['speech-ended',{speechID:payload.speechID}])}`);
    await new Promise(r=>setTimeout(r,100));
  }
  ws.close();
}
console.log(`PASS ${process.env.SAAS_TARGET}: Standard voice routing (self-hosted, fallback), Female/Male defaults, ceil(chars/15) also below zero, saved choices, legacy names, AST functions`);
process.exit(0);
