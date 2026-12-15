import test from 'node:test';
import assert from 'node:assert/strict';
import { replayBatch, replayChoice, validFrame } from './replay.js';
import { creatorDirectory } from './admin_site/creator_directory.js';

const box = { role:'button', x:30, y:100, w:970,h:45 };
const frame = { seq:0,ms:0,page:'dashboard',kind:'open',width:390,height:844,x:0,y:0,scroll:0,boxes:[box] };
const batch = { session:'132695d4-a58e-460c-aa7d-5686766043eb',version:1,frames:[frame] };
test('replay requires a separate versioned setting, bounded normalized geometry and no content',()=>{
    assert.ok(replayChoice({enabled:true,version:0}));
    assert.ok(!replayChoice({enabled:true,version:0,channelID:'1'}));
    assert.ok(!replayChoice({enabled:1,version:0}));
    assert.ok(replayBatch(batch));
    assert.ok(!replayBatch({...batch,frames:[frame,frame]}));
    assert.ok(!replayBatch({...batch,frames:[{...frame,ms:2},{...frame,seq:1}]}));
    for (const bad of [{version:0},{frames:[]},{session:'some name'},{frames:Array(13).fill(frame)},{creator_ref:'not permitted'}]) {
        assert.ok(!replayBatch({...batch,...bad}));
    }
    for (const bad of [{text:'private'},{page:'profile'},{page:'dashboard?token'},{kind:'input'},{ms:-1},{seq:600},
        {width:NaN},{height:1.5},{scroll:101},{x:-1},{boxes:Array(33).fill(box)}]) {
        assert.ok(!validFrame({...frame,...bad}));
    }
    for (const bad of [{role:'password'},{id:'private'},{value:'private'},{w:971},{x:0.25},{y:958},{h:0}]) {
        assert.ok(!validFrame({...frame,boxes:[{...box,...bad}]}));
    }
});
test('directory joins unique broadcasters, never a bot, shared ID, credential or profile field',()=>{
    const account = (id:string,name:string,type='twitch')=>({type,id,name,access_token:'secret'});
    const index = creatorDirectory([
        {_id:'a',accounts:[account('3','third'),account('3','third'),account(123 as unknown as string,'legacy'),account('1','first'),{...account('4','bot'),account_role:'bot'},account('6','a@b.c')]},
        {_id:'b',accounts:[account('1','duplicate'),account('3','other','kick')]}
    ],'a'.repeat(48));
    assert.equal(index.people.size,2);
    assert.equal([...index.people.values()][0].accounts.length,1);
    for(const id of ['1','4','6','5']) assert.throws(()=>index.resolve('twitch',id), /unavailable/);
    const twitch=index.resolve('twitch','3');
    const kick=index.resolve('kick','3');
    assert.notEqual(twitch.ref,kick.ref);
    assert.deepEqual(twitch.account,{platform:'twitch',name:'third',channelID:'3'});
    assert.doesNotMatch(JSON.stringify([...index.people.values()]),/secret|bot|a@b|duplicate/);
});
