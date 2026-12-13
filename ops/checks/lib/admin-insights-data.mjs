// Fabricated aggregate reports. No customer accounts or live experiment assignments.
const ago = seconds => new Date(Date.now() - seconds * 1000).toISOString();
const windowFor = days => ({days, from: ago(days * 86400), to: ago(0)});
const rate = (eligible, converted) => ({eligible, converted, rate: eligible ? converted/eligible : null});
const cohort = (key,n,r) => ({
  key, creators:n, d1:rate(n,Math.floor(n*.72)), d7:rate(n,r),
  d14:rate(Math.floor(n*.8),Math.floor(r*.6)), d30:rate(0,0), d60:rate(0,0), d90:rate(0,0),
});
export function insights(days, empty=false) {
  const stage=(stage,base,n,seconds)=>({
    stage,base,completed:n,median_seconds:n?seconds:null,p90_seconds:n?seconds*2:null,
    h1:rate(base,seconds>=3600?0:Math.floor(n*.65)), h24:rate(base,seconds>=86400?0:Math.floor(n*.9)), d7:rate(base,n),
  });
  const feature=(module,first,second,configured,never_used,used,abandoned,paid)=>({
    module,first,second,configured,never_used,used,abandoned:rate(used,abandoned),paid:rate(used,paid),
  });
  const result={
    window:windowFor(days),signups:100,
    stages:[stage('registration',200,100,120),stage('authorization',100,94,320),
      stage('configuration',100,72,540),stage('activation',100,60,650),
      stage('repeat',60,40,91000),stage('expansion',60,24,125000)],
    weeks:[cohort('2026-11-16',40,24),cohort('2026-11-23',60,16)],
    plans:[cohort('free',30,20),cohort('pro',30,20),cohort('unknown',40,0)],
    first_modules:[cohort('commands',30,25),cohort('tts',30,15),cohort('none',40,0)],
    breadth:[cohort('0',40,0),cohort('1',36,18),cohort('2',24,22)],
    activity:{weekly:rate(118,102),monthly:rate(86,45),inactive:41,reactivated:18,streaks:Array.from({length:12},(_,i)=>({weeks:i+1,creators:140-i}))},
    journeys:[{first:'tts',second:'none',creators:27},{first:'commands',second:'none',creators:9},{first:'commands',second:'tts',creators:21},{first:'tts',second:'commands',creators:3}],
    features:[feature('commands',30,3,56,23,33,13,2),feature('tts',30,21,51,0,51,12,10),
      ...['overlays','alerts','ai','timers','pets'].map(module=>feature(module,0,0,0,0,12,0,0)),
      feature('triggers',0,0,26,26,0,0,0)],
    coverage:['runtime','enrollment','acquisition','product','commercial'].map((source,i)=>({
      source,events:i===1?0:80,previous_events:200,last_at:ago(i===1?4*86400:90),
    })),
    modules:['commands','tts','overlays','alerts','pets','ai','moderation','timers','triggers','clips','games','roulettes','goals','analytics','rewards','sounds','widgets'].map((module,i)=>({
      module,last_use_at:i<2?ago(360):null,last_save_at:i<2?ago(500):null,uses:i<2?80:0,saves:i<2?18:0,
    })),
  };
  if(empty) return {...result,signups:0,stages:result.stages.map(s=>stage(s.stage,0,0,0)),
    weeks:[],plans:[],first_modules:[],breadth:[],journeys:[],features:[],
    coverage:result.coverage.map(({source})=>({source,events:0,previous_events:0,last_at:null})),
    modules:result.modules.map(({module})=>({module,uses:0,saves:0,last_use_at:null,last_save_at:null})),
    activity:{weekly:rate(0,0),monthly:rate(0,0),inactive:0,reactivated:0,streaks:[]}};
  return result;
}
export function health() {
  return {as_of:ago(0),producers:['api','bot','cron'].map((name,i)=>({
    name,last_seen_at:ago(i===1?620:15),last_event_at:ago(820),queued:521,dropped:0,
  })),queues:['runtime','product'].map((name,i)=>({
    name,pending:i?0:7,dead:i?3:0,oldest_due_seconds:i?null:718,accepted:521,deduplicated:42,rejected:i?3:0,exhausted:0,
  })),commercial:['polar','usage'].map((source,i)=>({
    source,cutoff_at:ago(120000),last_scan_at:ago(60),accepted:42,deduplicated:0,rejected:0,failures:i?1:0,halted:!!i,lag_seconds:i?60:515,
  }))};
}
export function experiments(enabled=false) {
  const n=enabled?40:0;
  return {window:windowFor(365),enabled,experiments:[{
    name:'onboarding_checklist_v1',enabled,rollout_percent:enabled?20:0,minimum_per_arm:100,ready:false,
    arms:['control','treatment'].map(variant=>({variant,exposed:n,activation_24h:rate(n,n/2),retention_d7:rate(0,0),conversion_d30:rate(0,0)})),
  }]};
}
