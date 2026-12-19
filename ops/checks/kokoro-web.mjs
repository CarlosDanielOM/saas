// Text to Speech page: the voice tiers and the Standard voice (Female / Male per language, other voice),
// against the built site with every API call mocked (nothing reaches production; previews never bill).
//   SAAS_BROWSER_TOOLS=<dir with playwright + @axe-core/playwright> scripts/saas-ops verify site-<run> --check ops/checks/kokoro-web.mjs
// Screenshots: SAAS_KOKORO_SHOTS (default /tmp/saas-kokoro-shots).
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
const require=createRequire((process.env.SAAS_BROWSER_TOOLS || '/opt/saas-browser-tools') + '/package.json');
const {chromium}=require('playwright');
const {default:AxeBuilder}=require('@axe-core/playwright');
const base=process.env.SAAS_PREVIEW_URL||'http://127.0.0.1:4216';
const shots=process.env.SAAS_KOKORO_SHOTS||`/tmp/saas-standard-tts-shots-${process.getuid?.() ?? 'user'}`;fs.mkdirSync(shots,{recursive:true});
const browser=await chromium.launch({headless:true,args:['--no-sandbox']});
const context=await browser.newContext();const page=await context.newPage();
const errors=[];page.on('pageerror',e=>errors.push(e.message));
const user={id:'999991',login:'test',display_name:'Test'};
const app={name:'Test',email:'test@example.invalid',language:'en',plan_tier:'free',actived:true,chat_enabled:true,twitch_user_id:'999991',has_permissions:true,up_to_date_permissions:true,administrating:[]};
await context.addInitScript(({user,app})=>localStorage.setItem('dimasite.session.v1',JSON.stringify({version:2,token:'test-only',createdAt:new Date().toISOString(),expiresAt:new Date(Date.now()+3600000).toISOString(),twitchUser:user,appUser:app,permissions:{}})),{user,app});
// A channel stored before the release: provider piper, Piper voices, no gender. The API normalizes on read;
// this mock returns what the API returns (Standard, male, derived voices).
let settings={channelID:'999991',channel:'test',enabled:true,provider:'kokoro',defaultLanguage:'es',
 voices:{en:'am_michael',es:'em_alex',gender:'male',override:null,qualityEn:'English_Trustworth_Man',qualityEs:'Spanish_ThoughtfulMan',qualityGender:'male',qualityOverride:null,cloneDefault:'gojo'},
 filters:{skipEmotes:true,stripLinks:true,normalizeWhitespace:true,maxLength:280,expressiveTags:{},freeformTags:false},queue:{maxItems:5},playback:{allOutputs:false}};
const voices=['af_bella','af_heart','am_michael','bf_emma','ef_dora','em_alex','em_santa','ff_siwis','jf_alpha'];
const featuredVoices={en:{female:'af_heart',male:'am_michael'},es:{female:'ef_dora',male:'em_alex'}};
const qualityVoices=[
 {id:'English_SereneWoman',name:'Serene Woman',language:'en',gender:'female'},
 {id:'English_Trustworth_Man',name:'Trustworthy Man',language:'en',gender:'male'},
 {id:'English_Aussie_Bloke',name:'Aussie Bloke',language:'en',gender:'male'},
 {id:'Spanish_SereneWoman',name:'Serene Woman',language:'es',gender:'female'},
 {id:'Spanish_ThoughtfulMan',name:'Thoughtful Man',language:'es',gender:'male'},
 {id:'Spanish_MaturePartner',name:'Mature Partner',language:'es',gender:'male'},
];
const featuredQualityVoices={en:{female:'English_SereneWoman',male:'English_Trustworth_Man'},es:{female:'Spanish_SereneWoman',male:'Spanish_ThoughtfulMan'}};
let saves=0;const saved=[];
let role='owner'; let previewError=''; const previewRequests=[];
// A short WAV body is enough for the player; the page only needs a playable blob.
const mp3=Buffer.alloc(44+1600);
mp3.write('RIFF');mp3.writeUInt32LE(mp3.length-8,4);mp3.write('WAVEfmt ',8);mp3.writeUInt32LE(16,16);
mp3.writeUInt16LE(1,20);mp3.writeUInt16LE(1,22);mp3.writeUInt32LE(8000,24);mp3.writeUInt32LE(16000,28);
mp3.writeUInt16LE(2,32);mp3.writeUInt16LE(16,34);mp3.write('data',36);mp3.writeUInt32LE(1600,40);
await context.addInitScript(()=>{
 window.revokedPreviewUrls=[];
 const revoke=URL.revokeObjectURL.bind(URL);
 URL.revokeObjectURL=url=>{window.revokedPreviewUrls.push(url);revoke(url);};
});
await context.routeWebSocket(/api\.domdimabot\.com|localhost:3000|127\.0\.0\.1:3000/, ws=>{
 ws.send('0'+JSON.stringify({sid:'fixture',upgrades:[],pingInterval:25000,pingTimeout:20000,maxPayload:1000000}));
 ws.onMessage(message=>{
  const m=String(message);
  if(m.startsWith('40')){const ns=m.slice(2).split(',')[0];ws.send(`40${ns},${JSON.stringify({sid:'preview-fixture'})}`);}
  if(m.startsWith('42/speech-preview/')){
   const match=m.match(/^42([^,]+),(\d+)(.*)$/);const body=JSON.parse(match[3])[1];previewRequests.push(body);
   const response=previewError?{error:true,code:previewError}:{error:false,data:{...body,credits:2,text:'0123456789abcdef',mimeType:'audio/wav',audio:mp3.toString('base64')}};
   setTimeout(()=>ws.send(`43${match[1]},${match[2]}${JSON.stringify([response])}`),400);
  }
 });
});
await context.route('**/*',async route=>{
 const url=new URL(route.request().url());
 if(url.origin===new URL(base).origin)return route.continue();
 if(!['api.domdimabot.com','localhost','127.0.0.1'].includes(url.hostname))return route.abort();
 let data={};
 if(url.pathname==='/users')data={id:'999991',username:'test'};
 else if(url.pathname==='/auth/session')data={twitch:user,app};
 else if(url.pathname.endsWith('/access')||url.pathname.startsWith('/auth/access/'))data={allowed:true,role:'owner'};
 else if(url.pathname==='/speech/settings/999991'){
  if(route.request().method()==='PUT'){const body=route.request().postDataJSON();saved.push(body);settings=body;saves++;}
  data={role,settings,...(route.request().method()==='GET'?{kokoroVoices:voices,featuredVoices,qualityBrand:'MiniMax',qualityVoices,featuredQualityVoices}:{qualityBrand:'MiniMax',qualityVoices,featuredQualityVoices})};
 }else if(url.pathname==='/speech/preview-session/999991')data={ticket:'f'.repeat(64)};
 else if(url.pathname==='/speech/favorites/999991')data=[];
 else if(url.pathname.includes('/live-status'))data={isLive:false,currentViewers:0};
 return route.fulfill({json:{error:false,status:200,data}});
});
const tts=page.locator('app-tts-page');
const effective=()=>page.locator('[data-testid="tts-standard-voice"] .lf-std__effective').innerText();
// Zoneless rendering: poll after every interaction instead of reading right away.
const expectEffective=async(pattern,label)=>{
 const deadline=Date.now()+5000;let text='';
 while(Date.now()<deadline){text=await effective();if(pattern.test(text))return;await page.waitForTimeout(50);}
 assert.match(text,pattern,label);
};
const noEngineNames=async label=>{
 const text=await tts.innerText();
 assert.doesNotMatch(text,/Piper|Kokoro|Fish Audio|Dima Voice|DeepInfra|OpenRouter|hosted by DomDimaBot|alojadas por DomDimaBot|\{\{/i,`${label}: no engine names, self-hosted quality claim, or uninterpolated placeholders on the page`);
};
const layout=async label=>{
 for(const colorScheme of ['dark','light']){
  await page.emulateMedia({colorScheme});
  // The site keeps its own theme (dark by default): apply it the way ThemeService does (html.dark + data-theme),
  // without a reload so the unsaved edits stay.
  await page.evaluate(theme=>{document.documentElement.classList.toggle('dark',theme==='dark');document.documentElement.setAttribute('data-theme',theme);},colorScheme);
  await page.waitForTimeout(500); // past the 140 ms colour transitions
  for(const width of [320,390,1280]){
   await page.setViewportSize({width,height:900});
   assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true,`${label} ${width} ${colorScheme}: no horizontal overflow`);
   const results=await new AxeBuilder({page}).include('app-tts-page').withTags(['wcag2a','wcag2aa','wcag21a','wcag21aa','wcag22aa']).analyze();
   assert.deepEqual(results.violations.map(v=>({id:v.id,nodes:v.nodes.length})),[],`${label} ${width} ${colorScheme}: WCAG AA ${JSON.stringify(results.violations.flatMap(v=>v.nodes.map(n=>[n.target.join(' '),n.any?.[0]?.message])))}`);
   const box=await page.locator('.lf-std__gender .lf-seg__opt').first().boundingBox();
   assert.ok(box.height>=44,'Female / Male are full-size touch targets');
   await page.screenshot({path:`${shots}/${label}-${width}-${colorScheme}.png`,fullPage:true});
  }
 }
 await page.emulateMedia({colorScheme:'dark'});await page.setViewportSize({width:1280,height:900});
};
try{
 await page.goto(base+'/test/modules/tts');
 await page.locator('input[name="tts-gender"]').first().waitFor();
 // Three tiers, by name: Standard (chosen), Quality (MiniMax, 1 credit / 5 chars), AI Voices.
 assert.deepEqual(await page.locator('.lf-engines input').evaluateAll(inputs=>inputs.map(input=>input.value)),['kokoro','minimax','fish']);
 assert.equal(await page.locator('input[value="kokoro"]').isChecked(),true);
 assert.match(await page.locator('.lf-engines').innerText(),/Standard[\s\S]*1 credit \/ 15 characters[\s\S]*Quality[\s\S]*1 credit \/ 5 characters[\s\S]*powered by MiniMax[\s\S]*Models may change[\s\S]*AI Voices/i);
 assert.equal(await page.locator('.lf-engine--soon input').count(),0);
 await noEngineNames('english');
 assert.equal(saves,0,'loading never saves');
 // Female / Male is the main control: Male (new-channel default) shows Alex for Spanish, the default language.
 const gender=page.locator('input[name="tts-gender"]');
 assert.deepEqual(await gender.evaluateAll(inputs=>inputs.map(input=>[input.value,input.checked])),[['female',false],['male',true]]);
 assert.match(await page.locator('.lf-std__gender').innerText(),/Female\s*Dora[\s\S]*Male\s*Alex/);
 await expectEffective(/English messages:\s*Michael[\s\S]*Spanish messages:\s*Alex/);
 assert.equal(await page.locator('.lf-std__other').getAttribute('open'),null,'the other voice is tucked away');
 // Preview: the voice the default language speaks with, by name; never an id on screen.
 const preview=page.locator('app-tts-voice-preview');
 await preview.getByRole('button').click();
 await page.waitForFunction(()=>document.querySelector('app-tts-voice-preview button')?.disabled);
 await preview.locator('audio').waitFor();
 assert.deepEqual(previewRequests.at(-1),{provider:'kokoro',voiceId:'em_alex',language:'es'});
 assert.match(await preview.innerText(),/Alex · 2 credits used/);
 assert.doesNotMatch(await preview.innerText(),/em_alex/);
 const firstUrl=await preview.locator('audio').getAttribute('src');
 const count=previewRequests.length;
 await preview.locator('audio').evaluate(audio=>{audio.pause();audio.currentTime=0;return audio.play().catch(()=>{});});
 assert.equal(previewRequests.length,count,'replay never asks again');
 // Female: both languages follow.
 await page.locator('.lf-seg__opt', { hasText: 'Female' }).click();
 await expectEffective(/English messages:\s*Heart[\s\S]*Spanish messages:\s*Dora/);
 await preview.locator('audio').waitFor({state:'detached'});
 assert.equal(await page.evaluate(url=>window.revokedPreviewUrls.includes(url),firstUrl),true,'a voice change releases the old sample');
 await preview.getByRole('button').click();await preview.locator('audio').waitFor();
 assert.deepEqual(previewRequests.at(-1),{provider:'kokoro',voiceId:'ef_dora',language:'es'});
 // Other voice: a Spanish voice replaces only the Spanish messages' voice.
 await page.locator('.lf-std__other > summary').click();
 const other=page.locator('#tts-other-voice');
 assert.match(await other.locator('option').first().innerText(),/None/);
 assert.ok((await other.locator('optgroup').evaluateAll(groups=>groups.map(group=>group.label))).includes('Spanish'));
 await other.selectOption('em_santa');
 await expectEffective(/English messages:\s*Heart[\s\S]*Spanish messages:\s*Santa/);
 await page.waitForFunction(()=>/Santa \(male\)/.test(document.querySelector('.lf-std__other > summary')?.textContent||''));
 for(const code of ['insufficient_credits','preview_busy','synthesis_failed']){
  previewError=code;await preview.getByRole('button').click();await preview.getByRole('alert').waitFor();
  assert.equal(await preview.locator('audio').count(),0,'failure has no audio player');
 }
 previewError='';
 await layout('standard');
 // Save: the stored choice plus the derived voices; the retired kokoroDefault is never sent.
 assert.equal(saves,0,'nothing is saved before Save');
 await page.getByRole('button',{name:/save tts settings/i}).click();
 await page.waitForFunction(()=>true);await page.waitForTimeout(400);
 assert.equal(saves,1);
 assert.deepEqual([saved[0].provider,saved[0].voices.gender,saved[0].voices.override,saved[0].voices.en,saved[0].voices.es],['kokoro','female','em_santa','af_heart','em_santa']);
 assert.equal('kokoroDefault' in saved[0].voices,false);
 await page.reload();await page.locator('input[name="tts-gender"]').first().waitFor();
 assert.equal(await page.locator('input[name="tts-gender"][value="female"]').isChecked(),true);
 assert.equal(await page.locator('.lf-std__other').getAttribute('open'),'','a saved other voice opens its section');
 assert.equal(await page.locator('#tts-other-voice').inputValue(),'em_santa');
 // Back to None, then the default language: the preview follows the English voice.
 await page.locator('#tts-other-voice').selectOption('');
 await page.locator('.lf-std .lf-select').first().selectOption('en');
 await expectEffective(/English messages:\s*Heart[\s\S]*Spanish messages:\s*Dora/);
 await preview.getByRole('button').click();await preview.locator('audio').waitFor();
 assert.deepEqual(previewRequests.at(-1),{provider:'kokoro',voiceId:'af_heart',language:'en'});
 // Quality (MiniMax): selectable, shows Powered by MiniMax + models-may-change note, Female/Male, Other voice, preview, and Standard becomes Backup.
 await page.locator('input[value="minimax"]').check();
 const qualityPanel=page.locator('[data-testid="tts-quality-voice"]');
 await qualityPanel.waitFor();
 assert.match(await qualityPanel.innerText(),/Quality voice[\s\S]*Powered by MiniMax[\s\S]*Models may change/i);
 assert.match(await page.locator('[data-testid="tts-standard-voice"] .lf-std__head').innerText(),/Backup voice/);
 await qualityPanel.locator('.lf-seg__opt', { hasText: 'Female' }).click();
 await page.waitForFunction(()=>/English messages:\s*Serene Woman[\s\S]*Spanish messages:\s*Serene Woman/.test(document.querySelector('[data-testid="tts-quality-voice"] .lf-std__effective')?.textContent||''));
 const qualityPreview=qualityPanel.locator('app-tts-voice-preview');
 await qualityPreview.getByRole('button').click();
 await qualityPreview.locator('audio').waitFor();
 assert.deepEqual(previewRequests.at(-1),{provider:'minimax',voiceId:'English_SereneWoman',language:'en'});
 await layout('quality');
 await page.getByRole('button',{name:/save tts settings/i}).click();await page.waitForTimeout(400);
 assert.deepEqual([saved.at(-1).provider,saved.at(-1).voices.qualityGender,saved.at(-1).voices.qualityEn,saved.at(-1).voices.qualityEs],['minimax','female','English_SereneWoman','Spanish_SereneWoman']);
 // AI Voices: its own voice picker, and the Standard voice becomes the backup.
 await page.locator('input[value="fish"]').check();
 await page.locator('#fish-default-voice').waitFor();
 assert.match(await page.locator('[data-testid="tts-standard-voice"] .lf-std__head').innerText(),/Backup voice/);
 assert.match(await page.locator('[data-testid="tts-standard-voice"] .lf-std__head').innerText(),/credits run out/);
 await noEngineNames('ai voices');
 await page.getByRole('button',{name:/save tts settings/i}).click();await page.waitForTimeout(400);
 assert.deepEqual([saved.at(-1).provider,saved.at(-1).voices.gender,saved.at(-1).voices.override,saved.at(-1).defaultLanguage],['fish','female',null,'en']);
 // Spanish (es-MX).
 app.language='es';
 await page.evaluate(()=>localStorage.setItem('userLanguage','es'));
 await page.reload();await page.locator('input[name="tts-gender"]').first().waitFor();
 assert.match(await page.locator('.lf-engines').innerText(),/Estándar[\s\S]*1 crédito \/ 15 caracteres[\s\S]*Calidad[\s\S]*1 crédito \/ 5 caracteres[\s\S]*MiniMax[\s\S]*Voces IA/i);
 assert.match(await page.locator('.lf-std__gender').innerText(),/Femenina[\s\S]*Masculina/);
 assert.match(await page.locator('[data-testid="tts-standard-voice"] .lf-std__head').innerText(),/Voz de respaldo/);
 await noEngineNames('spanish');
 await page.locator('input[value="minimax"]').check();
 await page.locator('[data-testid="tts-quality-voice"]').waitFor();
 await layout('quality-es');
 await page.locator('input[value="kokoro"]').check();
 await layout('standard-es');
 // Read-only users can't change the voice or request previews.
 role='admin';await page.reload();await page.locator('input[name="tts-gender"]').first().waitFor();
 assert.equal(await page.locator('app-tts-voice-preview button').isDisabled(),true,'read-only users cannot request previews');
 assert.equal(await page.locator('input[name="tts-gender"]').first().isDisabled(),true);
 assert.deepEqual(errors,[]);
 console.log('PASS TTS page: Standard / Quality (MiniMax) / AI Voices tiers (EN/ES), Powered by MiniMax & models-may-change copy, no self-hosted claim, Female/Male, other voice, previews, save, reload, backup-voice wording, read-only, 320/390/1280 dark+light WCAG 2.2 AA');
}finally{await browser.close();}
