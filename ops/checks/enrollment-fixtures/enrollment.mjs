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
