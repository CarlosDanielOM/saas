// Fabricated creator/aggregate samples. No live accounts.
const totals=(overrides={})=>({
  creators:0,channels:0,streams:0,closed:0,used:0,quiet_enabled:0,disabled:0,unknown:0,enabled:0,
  coverage:null,use_rate:null,repeated_creators:0,longest_streak:0,seconds:0,covered_seconds:0,uses:0,
  timed_uses:0,uses_per_hour:null,uses_per_stream:null,distinct_modules:0,...overrides,
});

export function engagement(days,scope='all',mode='normal') {
  const end=Date.UTC(2027,0,15,12);
  const at=d=>new Date(end-d*86400000).toISOString();
  const creator=scope==='creator';
  const base={
    window:{days,from:at(days),to:at(0)},totals:totals(),platforms:{twitch:totals(),kick:totals()},
    active_creators:0,module_creators:0,enabled_only_creators:0,depth:{quiet:0,exploring:0,adopting:0,integrated:0,power:0},
    modules:{},metrics:{},measurements:{tts_characters:0,tts_credits_spent:0,moderation:[]},
    repeat:{eligible:0,returned:0,rate:null},daily:[],
  };
  if(mode==='empty')return base;
  if(mode==='quiet') {
    const twitch=totals({creators:1,channels:1,streams:1,quiet_enabled:1,enabled:1,coverage:1,use_rate:0,uses_per_stream:0});
    return {...base,totals:twitch,platforms:{...base.platforms,twitch},active_creators:1,enabled_only_creators:1,
      depth:{...base.depth,quiet:1},daily:[{date:at(0).slice(0,10),streams:1,used:0,uses:0,seconds:0}]};
  }
  const both=totals({creators:creator?1:6,channels:creator?2:7,streams:10,closed:8,used:6,quiet_enabled:2,disabled:1,unknown:1,
    enabled:7,coverage:.8,use_rate:.6,repeated_creators:1,longest_streak:3,seconds:36000,covered_seconds:32400,uses:200,
    timed_uses:180,uses_per_hour:18,uses_per_stream:20,distinct_modules:4});
  const twitch=totals({...both,channels:creator?1:6,streams:8,closed:6,used:4,coverage:.75,use_rate:.5,enabled:5,seconds:28800,
    covered_seconds:25200,uses:160,timed_uses:140,uses_per_hour:17.5});
  const kick=totals({creators:1,channels:1,streams:2,closed:2,used:2,enabled:2,coverage:1,use_rate:1,repeated_creators:1,
    longest_streak:2,seconds:14400,covered_seconds:14400,uses:40,timed_uses:40,uses_per_hour:10,uses_per_stream:20,distinct_modules:1});
  return {...base,totals:both,platforms:{twitch,kick},active_creators:creator?1:5,module_creators:creator?1:4,enabled_only_creators:creator?0:1,
    depth:creator?{...base.depth,integrated:1}:{...base.depth,quiet:2,exploring:1,adopting:2,integrated:1},
    modules:{commands:{uses:120,streams:6,creators:creator?1:4,per_hour:10},tts:{uses:70,streams:4,creators:creator?1:2,per_hour:7},
      moderation:{uses:7,streams:2,creators:1,per_hour:.7},ai:{uses:3,streams:1,creators:1,per_hour:.3}},
    measurements:{tts_characters:8400,tts_credits_spent:27111,moderation:[{action:'ban',reason:'follow_bot',initiator:'automatic',count:7}]},
    metrics:{ai:{requests:3,tokens:14000,credits:1234},pets:{active_seconds:150},alerts:{delivered:17},triggers:{actions:8}},
    repeat:{eligible:4,returned:2,rate:.5},
    daily:Array.from({length:5},(_,i)=>({date:at(5-i).slice(0,10),streams:2,used:i?1:2,uses:20+i*10,seconds:7200}))};
}
