// Fabricated aggregate reports only. Shared by the isolated Admin checks.
const day = 86400000;
const at = n => new Date(Date.now()-n*day).toISOString();
const windowFor = days => ({days,from:at(days),to:at(0),retention_years:5});
const cohort = (days, eligible=0, returned=0) => ({from_hour_inclusive:days*24,to_hour_exclusive:days*24+24,
    eligible,returned,incomplete:48-eligible,rate:eligible?returned/eligible:null});
const counts = {uses:14933,active_channels:149,authorized_channels:109,ecosystem_channels:47,feature_configured:88};
const measurements = {tts_credits_spent:123450,tts_characters:77700,overlay_seconds:219000,stream_seconds:456123,
    commands_by_kind:{built_in:240,custom:6320},tts_by_tier:{standard:453,quality:120,ai:288},
    moderation:[{action:'ban',reason:'follow_bot',initiator:'automatic',count:91},
        {action:'timeout',reason:'spam',initiator:'automatic',count:43},{action:'message_deleted',reason:'rule',initiator:'automatic',count:14}]};
const membership=(creators,previous_creators,retained_creators)=>({creators,previous_creators,retained_creators,rate:previous_creators?retained_creators/previous_creators:null});
const names=['commands','tts','overlays','timers','ai','moderation','alerts','pets','triggers'];
export function ecosystem() {
    return {window:windowFor(30),active_creators_1d:32,active_creators_7d:73,active_creators_30d:128,
        new_creators:37,retained_creators:79,returning_creators:12,inactive_creators:23,
        goal:{year:2027,active_creators:1000,remaining:872,progress:.128},...counts,
        modules:Object.fromEntries(names.map((k,i)=>[k,{uses:[6560,741,2500,1540,852,148,897,712,983][i],
            active_creators:100-i*10,active_channels:111-i*10,authorized_channels:88-i*10,ecosystem_channels:23,
            adopted_creators:12-i,retained_creators:88-i*9,lost_creators:i+2,feature_configured:i+3}])),
        bands:{exploring:membership(48,52,36),adopting:membership(39,30,26),integrated:membership(28,20,17),power:membership(13,0,0)},
        pairs:[{modules:['commands','tts'],...membership(60,40,34)},{modules:['ai','pets'],...membership(12,0,0)}],
        retention:{days:365,signups:48,d1:cohort(1,38,26),d7:cohort(7,28,12),d30:cohort(30,8,2),d90:cohort(90)},
        metrics:{commands:{created:93,enabled:74},timers:{active:29},ai:{requests:944,tokens:541422,credits:202324},
            pets:{active_seconds:11732,sessions:41,interactions:712},overlays:{connected:2500,component:14331,active_seconds:219000},
            triggers:{activated:983,actions:1500},alerts:{delivered:1222}},
        measurements,streams:{identified:93,closed:81,seconds:456123,modules_total:299,modules_average:3.215,modules_max:8}};
}
export function summary(days=30) {
    return {window:windowFor(days),visitors:512,signups:48,active_creators:128,active_channels:149,authorized_channels:109,ecosystem_channels:47,
        creators_3plus:56,modules:{commands:111,tts:101},product_actions:{command_saved:{events:11,creators:9}},measurements,
        enrollment:{visitors:512,registration_starts:123,visitors_started:116,signups:48,signups_after_start:41,authorized_creators:33,
            broadcasters:{twitch:{accounts:38,creators:33},kick:{accounts:0,creators:0}},first_configuration_creators:28,first_execution_creators:23,
            d7:cohort(7,28,14),d30:cohort(30)},
        acquisition:[{source:'search',visitors:350,signups:28,activated:22},{source:'referral',visitors:162,signups:14,activated:9}],
        attribution:{model:'first_touch',attributed_signups:42,unattributed_signups:6,attributed_activated:31},
        funnel:[{step:'visit',unit:'visitors',count:512,conversion_from_previous:1},{step:'signup',unit:'creators',count:42,conversion_from_previous:.082},
            {step:'activity',unit:'creators',count:31,conversion_from_previous:.738}],
        samples:{events:15500,visit_events:519,signup_events:48,link_events:42,module_used_events:14891,module_activity_total:14933}};
}
export function commercial(days=30) {
    const daily=Array.from({length:days+1},(_,i)=>({date:at(days-i).slice(0,10),subscription_usd:i%3===0?18:0,
        pack_usd:i%4===0?10:0,cost_usd:1+i%7/10,credits:100000+i*112,payments:+(i%3===0)+ +(i%4===0)}));
    const sum=k=>daily.reduce((total,row)=>total+row[k],0);
    const subscription_usd=sum('subscription_usd'),pack_usd=sum('pack_usd'),total_usd=subscription_usd+pack_usd;
    return {window:windowFor(days),first_event_at:at(72),events:530,
        subscriptions:{payments:daily.filter(d=>d.subscription_usd).length,first_payments:3,renewals:daily.filter(d=>d.subscription_usd).length-3,
            upgrades:3,downgrades:1,trial_starts:9,trial_conversions:2,cancellations:3,active_paid:25,premium:16,pro:9,mrr_usd:219.5,
            churned:2,starting_paid:24,churn_rate:2/24,signups:48,converted_signups:3,conversion_rate:3/48,avg_days_to_pay:4.7},
        revenue:{total_usd,subscription_usd,pack_usd,paying_creators:15,unknown_amounts:0,observed_ltv_usd:65.75,lifetime_payers:45},
        credits:{granted:9320121,consumed:sum('credits'),debited:90,purchased:800000,pack_orders:pack_usd/10,
            pack_buyers:6,repeat_buyers:2,avg_days_between_purchases:8.5,eligible_creators:88,converted_creators:5,pack_conversion_rate:5/88,
            by_plan:['free','premium','pro'].map((plan,i)=>({plan,creators:10+i,consumed:100000*(1+i),avg_credits:100000*(1+i)/(10+i)}))},
        costs:{known_usd:sum('cost_usd'),missing:3,measured:412,contribution_usd:null,margin:null},
        features:[{feature:'commands',creators:100,uses:6560,credits:0,credit_value_usd:0,cost_usd:null,missing_costs:0,contribution_usd:null,margin:null,
            previous_creators:60,retained_creators:52,retention_rate:52/60,paid_creators:15},
            {feature:'tts',creators:50,uses:741,credits:2400000,credit_value_usd:24,cost_usd:8,missing_costs:0,contribution_usd:16,margin:2/3,
            previous_creators:32,retained_creators:24,retention_rate:.75,paid_creators:11},
            {feature:'ai',creators:42,uses:852,credits:13233,credit_value_usd:.13233,cost_usd:null,missing_costs:3,contribution_usd:null,margin:null,
            previous_creators:0,retained_creators:0,retention_rate:null,paid_creators:4}],
        segments:{new_exploring:25,active_free:46,engaged_free:12,paying:25,frequent_buyers:2,at_risk:23,returning:12},daily};
}
export function reportData(path,query) {
    const days=Number(query.get('days')||30);
    if(path==='/admin-site/growth/commercial')return commercial(days);
    if(path==='/admin-site/growth/ecosystem')return ecosystem();
    if(path==='/admin-site/growth/summary')return summary(days);
}
