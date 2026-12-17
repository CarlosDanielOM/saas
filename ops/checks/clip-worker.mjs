// scripts/saas-ops verify cron-<run> --dependency mongo --dependency redis --fixtures ops/checks/clip-worker-fixtures --test-env ops/checks/clip-worker-fixtures/test-env.json --check ops/checks/clip-worker.mjs
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync, readdirSync, renameSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';

assert.equal(process.env.MONGO_URI, 'mongodb://mongo:27017/clip_worker_test');
assert.equal(process.env.DRAGONFLY_HOST, 'redis');
const root = '/tmp/saas-fixtures/';
const load = name => import('/app/dist/'+name+'.js');
const clips = name => load('utils/ai/clip_recommendations/'+name);
const {getMongoDBConnection} = await load('utils/databases/mongodb.database');
const {getDragonflyClient} = await load('utils/databases/dragonfly.database');
const db = await getMongoDBConnection('clip-check');
const cache = await getDragonflyClient('clip-check');
const {default:Users} = await load('schemas/users.schema');
const {ClipRecommendationSchema:Records} = await load('schemas/clip_recommendation.schema');
const {enqueueClipRecommendationJob,CLIP_RECOMMENDATIONS_DEAD_LETTER_KEY} = await clips('clip_recommendations_queue');
const {calculateClipRecommendationCredits:price} = await clips('vod_clip_recommendation_runner');
assert.deepEqual([1,60,61,61.1].map(price),[2750,2750,2800,2850]);
const {clipCheckpoint} = await clips('clip_checkpoints');
let calls=0;
const run = async () => ++calls;
assert.equal(await clipCheckpoint('one','a',run),1);
assert.equal(await clipCheckpoint('one','a',run),1);
assert.equal(await clipCheckpoint('one','b',run),2);
assert.equal(await clipCheckpoint('two','a',run),3);
await assert.rejects(clipCheckpoint('one','a',run,async()=>{throw Error('lost')}), /lost/);

const ff = args => execFileSync('ffmpeg',['-v','error','-nostdin','-threads','2',...args]);
ff(['-f','lavfi','-i','color=black:s=960x540:r=6:d=321','-f','lavfi','-i','sine=frequency=400:duration=321',
    '-c:v','libx264','-threads','2','-preset','ultrafast','-c:a','aac',root+'source.mp4']);
const events = () => readFileSync(root+'events','utf8').trim().split('\n').map(line=>JSON.parse(line));
for (const channelID of ['7101','7102','7103','7104','7105']) {
    const retry = channelID === '7105';
    if (retry) {
        // Two review slots. On queue retry the first review and all four audio windows must be cached.
        ff(['-stream_loop','2','-i',root+'source.mp4','-t','907','-c','copy',root+'long.mp4']);
        renameSync(root+'long.mp4',root+'source.mp4');
    }
    await Users.collection.insertOne({accounts:[{id:channelID,type:'twitch'}],language:channelID==='7102'?'es':'en',polar_sh_customer_id:'fixture'});
    await cache.set('twitch:'+channelID+':ai:credits',JSON.stringify({version:3,limit:9999,used:0,balance:9999,available:true,status:'available'}));
    const {job,enqueued}=await enqueueClipRecommendationJob({channelID,channel:'fixture',source:channelID==='7102'?'stream_offline':'manual',
        vodID:channelID,vodUrl:'https://fixture.invalid/videos/'+channelID,vodDurationMinutes:retry?16:6});
    assert(enqueued);
    let doc;
    let dead = false;
    for(let n=0;n<360;n++){
        doc=await Records.findOne({queueJobID:job.id}).lean();
        if(doc?.status==='failed') {
            dead = (await cache.lRange(CLIP_RECOMMENDATIONS_DEAD_LETTER_KEY,0,-1)).some(raw=>JSON.parse(raw).id===job.id);
        }
        if(dead||doc?.notificationStatus==='not_required') break;
        await sleep(250);
    }
    assert.ok(doc,'worker did not consume job');
    const seen=events().filter(e=>e.channelID===channelID);
    if(channelID==='7103'||channelID==='7104'){
        assert.equal(doc.status,'failed');
        assert.ok(dead,'terminal failure was not dead-lettered');
        assert.match(doc.errorMessage,channelID==='7103'?/zero candidates/i:/403/);
        assert.equal(seen.length,channelID==='7103'?2:1);
        assert.equal(doc.billingStatus,'pending');
        continue;
    }
    assert.equal(doc.status,'completed',doc.errorMessage);
    assert.equal(doc.billingStatus,'charged');
    assert.equal(doc.notificationStatus,'not_required');
    assert.equal(doc.costCredits,2750);
    assert.equal(doc.modelID,'qwen/qwen3.8-omni-flash + meta/muse-ember-1.1');
    assert.deepEqual(seen.map(e=>e.type),retry
        ? ['audio','audio','audio','audio','video','video','video','video','charge']
        : ['audio','audio','video','charge']);
    assert.equal(seen.at(-1).cost,2.75);
    assert.equal(seen.at(-1).externalId,'clip-recommendation-charge:'+job.id);
    if (retry) {
        assert.deepEqual(doc.candidates.map(c=>c.status),['approved','rejected']);
        assert.equal(doc.approvedCount,1);
        assert.match(doc.candidates[1].videoWhy,/already included|already in another/);
        continue;
    }
    assert.equal(doc.candidates.length,1);
    const [c]=doc.candidates;
    if(channelID==='7101'){
        assert.equal(c.status,'approved');
        assert.deepEqual([c.startSeconds,c.endSeconds,c.reason],[297,309,'Better title']);
        assert.equal(c.s3Key,'clip-recommendations/7101/'+doc._id+'/'+c._id+'.mp4');
    }else{
        assert.equal(c.status,'rejected');
        assert.equal(c.videoWhy,'Falta el remate.');
        assert.equal(doc.approvedCount,0);
    }
}
assert.deepEqual(events().filter(e=>e.type==='upload').map(e=>e.key.split('/')[1]),['7101','7105','7105']);
for(const [file,height,fps,duration,clock] of [['model.mp4',480,'3/1',29,true],['7101.mp4',540,'6/1',12,false]]){
    const streams=JSON.parse(execFileSync('ffprobe',['-v','error','-show_entries','stream=codec_name,height,r_frame_rate,duration','-of','json',root+file])).streams;
    assert.equal(streams[0].height,height);
    assert.equal(streams[0].r_frame_rate,fps);
    assert.equal(streams[1].codec_name,'aac');
    assert(Math.abs(Number(streams[0].duration)-duration)<.2);
    const pixels=ff(['-i',root+file,'-frames:v','1','-vf','crop=120:60:0:0,format=gray','-f','rawvideo','-']);
    assert.equal(pixels.some(v=>v>180),clock);
}
assert.equal(readdirSync('/tmp').some(f=>f.startsWith('clip-recommendations-')),false);
await cache.quit();await db.disconnect();
console.log('PASS supervised VOD clip worker, bilingual review, offsets, deduplication, FFmpeg clock and source cut, pricing, idempotency, checkpoints, uncharged failures');
process.exit(0);
