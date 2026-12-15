// Use the existing API account-deletion or bot moderation fixture alongside this file.
import './providers.mjs';
import fs from 'node:fs';
import assert from 'node:assert/strict';
const dir = '/tmp/saas-fixtures';
const original = globalThis.fetch;
const json = (v, status=200) => Response.json(v, {status});
const preferences = new Map();
const granted = {version:0,product_analytics:true,wrapped:true,personalization:false,same_product_offers:false,cross_product_offers:false};
globalThis.fetch = async (input, options={}) => {
  const url = new URL(input.url ?? input);
  const method=options.method || input.method || 'GET';
  if(url.hostname==='api.twitch.tv' && url.pathname==='/helix/users' && new Headers(options.headers ?? input.headers).get('authorization')==='Bearer test-401')
    return json({data:[{id:'401',login:'owner401',email:'fixture@example.invalid',display_name:'Owner'}]});
    if (/^(sandbox-)?api\.polar\.sh$/.test(url.hostname) && /^\/v1\/customers\/?$/.test(url.pathname) && method === 'POST') {
        const body = JSON.parse(typeof options.body === 'string' ? options.body : await input.clone().text());
        const now = new Date().toISOString();
        return new Response(JSON.stringify({ id: '00000000-0000-4000-8000-000000000777', created_at: now, modified_at: null, metadata: body.metadata || {},
            external_id: body.external_id ?? null, email: body.email, email_verified: false, type: 'individual', name: body.name ?? null,
            billing_address: null, tax_id: null, locale: null, organization_id: '00000000-0000-4000-8000-000000000001', deleted_at: null,
            avatar_url: 'https://avatar.invalid/a.png' }), { status: 201, headers: { 'content-type': 'application/json' } });
    }
  if (url.hostname !== 'dima-growth') return original(input,options);
  const headers = new Headers(options.headers);
  const ref = headers.get('X-Creator-Ref');
  if (url.pathname.startsWith('/v1/creator-') || url.pathname === '/v1/creators' || url.pathname.startsWith('/v1/replays')) {
    assert.equal(method,'GET');
    assert.equal(headers.get('Authorization'), 'Bearer '+process.env.GROWTH_ADMIN_READ_KEY);
    assert.equal(options.redirect,'error');
    if(fs.existsSync(dir+'/report-down'))return json({message:'private detail'},500);
    const refs=JSON.parse(fs.readFileSync(dir+'/report-refs','utf8'));
    const at = '2026-12-15T00:00:00Z';
    const window={days:Number(url.searchParams.get('days')),from:'2026-12-08T00:00:00Z',to:at,creator_ref:refs[0]};
    const bad=fs.existsSync(dir+'/report-malformed');
    if(url.pathname==='/v1/creator-health'){
      assert.equal(ref,null);
      const period={active:true,streams:1,used:1,quiet_enabled:0,disabled:0,unknown:0,uses:2,modules:{commands:2},secret:'private detail'};
      return json({window,truncated:false,creators:[...refs,'f'.repeat(64)].map(creator_ref=>({
        creator_ref,current:period,previous:period,last_active_at:at,setup_at:at,setup_module:'commands',
        first_stream_at:at,first_stream:'used',setup_used:true,lost_modules:bad?['private detail']:[],
        signup_at:null,paid_at:null,cancel_at:null,cancel_status:null,before_paid:null,before_cancel:null
      }))});
    }
    if(url.pathname==='/v1/creator-timeline'){
      assert.ok(refs.includes(ref));
      await new Promise(resolve=>setTimeout(resolve,80));
      const i=refs.indexOf(ref);
      return json({window,truncated:false,events:[
        {at,kind:'stream',platform:'twitch',state:'used',count:i+1,modules:{commands:i+1},stream_ref:ref},
        {at,kind:'replay',session:bad?'private detail':'aaaaaaaa-bbbb-4222-8999-'+String(i).padStart(12,'0'),
          errors:i,repeats:0,frames:['private detail']}]});
    }
    if(url.pathname==='/v1/creators') {
      assert.equal(ref,null);
      return json({window:{days:Number(url.searchParams.get('days'))},truncated:false,
        creators:[...refs,'f'.repeat(64)].map((creator_ref,i)=>({creator_ref,active:true,modules:{commands:3},uses:3,
          live_modules:{commands:2},streams:2,used:1,credits:i+7,private_data:'private detail'}))});
    }
    const sessions=refs.map((creator_ref,i)=>({creator_ref,id:'aaaaaaaa-bbbb-4222-8999-'+String(i).padStart(12,'0'),
      started_at:new Date().toISOString(),duration_ms:25,frame_count:1,clicks:0,errors:0,repeats:0,pages:['commands'],secret:'private detail'}));
    if(url.pathname==='/v1/replays')return json({truncated:false,sessions:sessions.filter(s=>!ref||ref===s.creator_ref)});
    const session=sessions.find(s=>url.pathname.endsWith('/'+s.id));
    if(!session)return json({},404);
    return json({...session,frames:[{seq:0,ms:25,page:'commands',kind:'open',width:320,height:780,x:0,y:0,scroll:0,boxes:[]}]});
  }
  if(url.pathname==='/v1/replay/preference'||url.pathname==='/v1/replay'){
    assert.equal(headers.get('Authorization'), 'Bearer '+process.env.GROWTH_PREFERENCES_KEY);
    assert.equal(options.redirect,'error');
    const refs=JSON.parse(fs.readFileSync(dir+'/report-refs','utf8'));
    if(method==='GET' && ref===refs[1])return json({enabled:false,version:3});
    assert.equal(ref,refs[0]);
    if (fs.existsSync(dir+'/report-down')) return json({error:'private detail'},503);
    if(url.pathname==='/v1/replay'){
      assert.equal(method,'POST');
      const data=JSON.parse(options.body);
      if (data.version!==1) return json({},409);
      assert.equal(data.frames.length,12);
      return new Response(null,{status:204});
    }
    if(method==='GET')return json({enabled:false,version:0});
    assert.equal(method,'PUT');
    return json({enabled:JSON.parse(options.body).enabled,version:1});
  }
  if (['/v1/commercial','/v1/ecosystem','/v1/summary','/v1/insights','/v1/engagement','/v1/experiments'].includes(url.pathname)) {
    assert.equal(method,'GET');
    assert.equal(headers.get('Authorization'), 'Bearer '+process.env.GROWTH_ADMIN_READ_KEY);
    if(url.pathname==='/v1/engagement' && ref!==null) {
      assert.match(ref,/^[a-f0-9]{64}$/);
      assert.equal(options.redirect,'error');
      assert.deepEqual([...url.searchParams.keys()],['days']);
      const refs=JSON.parse(fs.readFileSync(dir+'/report-refs','utf8'));
      assert.ok(refs.includes(ref));
      await new Promise(resolve=>setTimeout(resolve,125));
      return json({window:{days:Number(url.searchParams.get('days'))},uses:refs.indexOf(ref)+1});
    }
    assert.equal(ref,null);
    assert.equal(options.redirect,'error');
    if (fs.existsSync(dir+'/report-down')) return json({error:'internal fixture detail'},500);
    return json({window:{days:Number(url.searchParams.get('days')??30)},endpoint:url.pathname});
  }
  const role = ({'/v1/preferences':'PREFERENCES','/v1/events':'INGEST','/v1/product-events':'PRODUCT','/v1/creator':'ERASE'})[url.pathname];
  assert.ok(role && process.env['GROWTH_'+role+'_KEY']);
  assert.equal(headers.get('Authorization'), 'Bearer '+process.env['GROWTH_'+role+'_KEY']);
  const data = options.body ? JSON.parse(options.body) : {};
  fs.appendFileSync(dir+'/growth.jsonl', JSON.stringify({role,ref,data})+'\n');
  if (role === 'PREFERENCES') {
    const current = preferences.get(ref) ?? granted;
    if (options.method === 'GET') return json(current);
    if (data.version !== current.version) return json({},409);
    if (Object.keys(data).length !== 6) return json({},400);
    const next = {...data,version:current.version+1};
    preferences.set(ref,next);
    return json(next);
  }
  if (role === 'ERASE') {
    if (fs.existsSync(dir+'/unavailable')) return json({},503);
    preferences.delete(ref);
    return json({erased:true});
  }
  return json({accepted:data.events.length,deduplicated:0});
};
