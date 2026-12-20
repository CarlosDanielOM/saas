#!/bin/sh
# Private growth engine, disposable PostgreSQL only. Test event ingestion, identity,
# adoption metrics and creator-scoped UTC year recaps with the exact release binary.
set -eu
test "$SAAS_TARGET" = growth
test "$DATABASE_URL" = 'postgres://postgres@postgres:5432/observability_test?sslmode=disable'
base=http://127.0.0.1:3212
readkey=$GROWTH_READ_KEY
writekey=$GROWTH_INGEST_KEY
request() {
    expected=$1
    shift
    code=$(curl -sS --max-time 10 -o /tmp/growth-body -w '%{http_code}' "$@")
    if [ "$code" != "$expected" ]; then
        echo "Expected HTTP $expected, received $code"
        cat /tmp/growth-body
        exit 1
    fi
}
post() {
    request "$1" -H "Authorization: Bearer $writekey" -H 'Content-Type: application/json' --data-binary "$2" "$base/v1/events"
}
summary() {
    request 200 -H "Authorization: Bearer $readkey" "$base/v1/summary?days=30"
}
check() {
    jq -e "$1" /tmp/growth-body >/dev/null || { cat /tmp/growth-body; exit 1; }
}
request 401 "$base/v1/summary"
request 401 -H "Authorization: Bearer $writekey" "$base/v1/summary"
request 401 -H "Authorization: Bearer $readkey" -H 'Content-Type: application/json' -d '{}' "$base/v1/events"
request 400 -H "Authorization: Bearer $readkey" "$base/v1/summary?days=1828"
request 415 -H "Authorization: Bearer $writekey" -H "Content-Type: text/plain" -d '{}' "$base/v1/events"
head -c 65537 /dev/zero >/tmp/oversize
post 413 @/tmp/oversize
request 200 -H "Authorization: Bearer $readkey" "$base/v1/summary?days=365"
check '.window.retention_years==5 and .window.days==365'
summary
check '.active_channels==0 and .visitors==0'

creator=$(printf '%064x' 31)
other=$(printf '%064x' 32)
anon=$(printf '%064x' 12)
channel=$(printf '%064x' 99)
stream=$(printf '%064x' 81)
# Three consecutive days ending yesterday, entirely in one calendar year.
end=$(( $(date -u +%s) / 86400 * 86400 - 43200 ))
case "$(date -u -d "@$end" +%m%d)" in 0101|0102) end=$((end-172800));; esac
year=$(date -u -d "@$end" +%Y)
last=$(date -u -d "@$end" +%F)
middle=$(date -u -d "@$((end-86400))" +%F)
first=$(date -u -d "@$((end-172800))" +%F)
visit='{"type":"visit","event_id":"00000000000000000000000000000001","occurred_at":"'$first'T09:00:00Z","anon_ref":"'$anon'","source":"referral","campaign":"español"}'
signup='{"type":"signup","event_id":"00000000000000000000000000000002","occurred_at":"'$first'T10:00:00Z","anon_ref":"'$anon'","creator_ref":"'$creator'"}'
use() {
    printf '{"type":"module_used","event_id":"%032x","occurred_at":"%sT12:00:00Z","creator_ref":"%s","channel_ref":"%s","stream_ref":"%s","platform":"%s","scope":"%s","module":"%s","count":%d}' \
      "$1" "$2" "$creator" "$channel" "$stream" "$3" "$4" "$5" "$6"
}
command=$(use 3 "$first" twitch authorized commands 4)
timer=$(use 4 "$middle" twitch authorized timers 8)
overlay=$(use 5 "$middle" kick ecosystem overlays 2)
trigger=$(use 6 "$last" kick ecosystem triggers 3)
batch() {
    printf '{"events":[%s]}' "$1"
}

post 400 "$(batch "$visit,{}")"
post 400 "$(batch "$(echo "$visit" | jq '.message="forbidden"')")"
post 400 "$(batch "$(echo "$visit" | jq '.campaign="a\u0000b"')")"
post 400 "$(batch "$(echo "$visit" | sed 's/español/invalid/')" | sed 's/invalid/\\ud800/')"
post 400 "$(batch "$visit") {}"
printf '%s' "$(batch "$visit")" | sed "s/español/$(printf '\377')/" > /tmp/bad-utf8
post 400 @/tmp/bad-utf8
post 400 "$(batch "$(use 7 "$first" twitch authorized commands 1000001)")"
summary
check '.visitors==0 and .active_creators==0'

# Reordered delivery and retries under a different batch boundary.
link=$(echo "$signup" | jq -c '.type="link" | .anon_ref=("f"*64) | .event_id=("f"*32)')
post 200 "$(batch "$link")"
check '.accepted==1'
post 200 "$(batch "$signup,$trigger,$overlay")"
check '.accepted==3'
post 200 "$(batch "$visit,$command,$timer,$trigger")"
check '.accepted==3 and .deduplicated==1'
post 200 "$(batch "$command,$timer,$overlay,$trigger")"
check '.accepted==0 and .deduplicated==4'
conflict=$(echo "$signup" | jq -c --arg creator "$other" '.creator_ref=$creator|.event_id="00000000000000000000000000000008"')
post 409 "$(batch "$(use 9 "$first" twitch authorized tts 100),$conflict")"
summary
check '.visitors==1 and .signups==1 and .active_creators==1 and .active_channels==2 and .authorized_channels==1 and .ecosystem_channels==1 and .creators_3plus==1 and .modules.timers==1 and .modules.overlays==1'
check '(.funnel|map(.count))==[1,1,1] and .acquisition[0].source=="referral" and .acquisition[0].activated==1 and .samples.module_activity_total==17'
wrap="$base/v1/wrap?year=$year"
request 401 -H "X-Creator-Ref: $creator" "$wrap"
request 400 -H "Authorization: Bearer $readkey" "$wrap"
request 400 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $creator" "$base/v1/wrap?year=2000"
request 200 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $other" "$wrap"
check '.uses==0 and .active_channels==0 and .identified_streams==0'
request 200 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $creator" "$wrap"
check '.uses==17 and .identified_streams==2 and .active_channels==2 and .active_days==3 and .longest_streak_days==3 and .top_module=="timers" and .platforms.twitch==12 and .platforms.kick==5 and .busiest_day_uses==10 and (.monthly_uses|length)==12 and (.monthly_uses|add)==17'
check ".busiest_day==\"$middle\" and .first_active_day==\"$first\" and .last_active_day==\"$last\""
# 100 simultaneous timestamps on one busy channel must collapse into one
# daily aggregate and must not be multiplied by replays.
jq -cn --argjson e "$command" '{events:[range(100;200) as $n | $e + {event_id:("00000000000000000000000000000"+($n|tostring))}]}' >/tmp/growth-busy
post 200 @/tmp/growth-busy
check '.accepted==100 and .deduplicated==0'
post 200 @/tmp/growth-busy
check '.accepted==0 and .deduplicated==100'
post 409 "$(batch "$(use 3 "$first" twitch authorized commands 97)")"
request 200 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $creator" "$wrap"
check '.uses==417 and .modules.commands==404 and .identified_streams==2'
# A channel can use a module without identifying a creator.
guest=$(use 222 "$last" twitch ecosystem sounds 2 | jq -c 'del(.creator_ref,.stream_ref) | .channel_ref=("e"*64)')
post 200 "$(batch "$guest")"
summary
check '.active_channels==3 and .active_creators==1 and .ecosystem_channels==2 and .samples.module_activity_total==419'
echo 'Verified PostgreSQL writes, retries, atomic conflicts, strict UTF-8, role separation, adoption and annual recaps'
# Exercise the new fields on the release binary. Validate the same report
# against global and creator-scoped activity, including unrelated creators.
mod=$(use 1300 "$middle" twitch authorized moderation 1 | jq -c '.+{action:"ban",reason:"follow_bot",initiator:"automatic",outcome:"applied"}')
manual=$(echo "$mod" | jq -c '.event_id=("a"*32)|.reason="scam"|.initiator="manual"')
tts=$(use 1301 "$middle" twitch authorized tts 3 |jq -c '.+{tts_characters:777,voice_tier:"standard",credits_spent:52,input_origin:"twitch",measured_by:"provider"}')
custom=$(use 1302 "$middle" twitch authorized commands 4 |jq -c '.command_kind="custom"')
duration=$(use 1303 "$middle" twitch authorized overlays 2 |jq -c '.overlay_seconds=640')
ended=$(use 1304 "$middle" twitch authorized commands 1 |jq -c 'del(.count,.module)|.type="stream_ended"|.stream_seconds=3600')
organic=$(use 1305 "$middle" twitch ecosystem tts 1 |jq -c 'del(.creator_ref,.stream_ref)|.tts_characters=11|.voice_tier="quality"')
for item in "$(echo "$tts"|jq -c '.voice_tier="minimax"')" "$(echo "$mod"|jq -c '.outcome="already_banned"')" "$(echo "$mod"|jq -c 'del(.reason)')" "$(echo "$tts"|jq -c '.tts_characters=1.5')" "$(echo "$ended"|jq -c '.stream_seconds=604801')"; do
    post 400 "$(batch "$item")"
done
typed=$(batch "$mod,$manual,$tts,$custom,$duration,$ended,$organic")
post 200 "$typed"
check '.accepted==7'
post 200 "$typed"
check '.deduplicated==7'
post 409 "$(batch "$(echo "$tts"|jq -c '.measured_by="cdom"')")"
post 400 "$(batch "$(echo "$tts"|jq -c '.input_origin="kick"')")"
request 200 -H "Authorization: Bearer $readkey" -H "X-Event-ID: $(echo "$tts"|jq -r .event_id)" "$base/v1/provenance"
check '.trigger=="twitch" and .input_origin=="twitch" and .offer_rule=="runtime_excluded" and .fields.tts_characters.source=="provider" and .fields.credits_spent.source=="cdom_business" and (.fields|has("creator_ref")|not)'
post 409 "$(batch "$(echo "$mod"|jq -c '.reason="spam"')")"
post 409 "$(batch "$(echo "$ended"|jq -c '.event_id=("b"*32)')")"
summary
check '.measurements.tts_credits_spent==52 and .measurements.tts_characters==788 and .measurements.overlay_seconds==640 and .measurements.stream_seconds==3600 and .measurements.commands_by_kind.custom==4 and .measurements.tts_by_tier.standard==3 and .measurements.tts_by_tier.quality==1 and (.measurements.moderation|length)==2'
request 200 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $creator" "$wrap"
check '.uses==428 and .measurements.stream_seconds==3600 and .measurements.tts_characters==777 and .identified_streams==2 and (.measurements.moderation|map(select(.action=="ban" and .reason=="follow_bot" and .initiator=="automatic").count)|add)==1'
unrelated=$(use 1306 "$middle" kick authorized tts 3 |jq -c --arg owner "$other" '.creator_ref=$owner | .channel_ref=("d"*64) | .tts_characters=50')
post 200 "$(batch "$unrelated")"
check '.accepted==1'
# Exercise the role boundary on the released HTTP binary as well as storage.
prefs="$base/v1/preferences"
header="X-Creator-Ref: $creator"
getsignals() {
    request 200 -H "Authorization: Bearer $GROWTH_SIGNALS_KEY" -H "$header" "$base/v1/signals?purpose=$1"
}
putprefs() {
    request "$1" -X PUT -H "Authorization: Bearer $GROWTH_PREFERENCES_KEY" -H "$header" -H 'Content-Type: application/json' --data-binary "$2" "$prefs"
}
record() {
    request "$1" -H "Authorization: Bearer $2" -H 'Content-Type: application/json' --data-binary "$4" "$base/v1/$3-events"
}
request 401 -H "Authorization: Bearer $writekey" -H "$header" "$prefs"
request 401 -H "Authorization: Bearer $readkey" -H "$header" "$base/v1/signals?purpose=personalization"
request 200 -H "Authorization: Bearer $GROWTH_PREFERENCES_KEY" -H "$header" "$prefs"
check '.version==0 and .wrapped and .product_analytics and (.personalization or .same_product_offers or .cross_product_offers | not)'
getsignals same_product_offers
check '.signals=={}'
grant='{"version":0,"wrapped":true,"product_analytics":true,"personalization":true,"same_product_offers":true,"cross_product_offers":true}'
putprefs 400 '{"version":0}'
putprefs 200 "$grant"
check '.version==1'
putprefs 200 "$grant"
check '.version==1'
putprefs 409 "$(echo "$grant"|jq '.wrapped=false')"
# BusyBox has whole-second timestamps. Cross the grant second before emitting.
sleep 1
dashboard=$(jq -nc --arg ref "$creator" --arg at "$(date -u +%FT%TZ)" '{events:[{type:"product_action",creator_ref:$ref,event_id:("e"*32),occurred_at:$at,product_action:"command_saved"}]}')
purchase=$(echo "$dashboard"|jq '.events[0]|=. + {event_id:("f"*32),product_action:"credit_pack_purchased"}')
post 400 "$dashboard"
record 401 "$writekey" product "$dashboard"
record 400 "$GROWTH_PRODUCT_KEY" product "$purchase"
record 400 "$GROWTH_BUSINESS_KEY" business "$dashboard"
record 400 "$GROWTH_PRODUCT_KEY" product "$(echo "$dashboard"|jq '.events[0].platform="twitch"')"
record 400 "$GROWTH_PRODUCT_KEY" product "$(echo "$dashboard"|jq '.events[0].purpose="personalization"')"
record 200 "$GROWTH_PRODUCT_KEY" product "$dashboard"
record 200 "$GROWTH_PRODUCT_KEY" product "$dashboard"
check '.deduplicated==1'
record 409 "$GROWTH_PRODUCT_KEY" product "$(echo "$dashboard"|jq '.events[0].product_action="voice_selected"')"
record 200 "$GROWTH_BUSINESS_KEY" business "$purchase"
summary
check '.product_actions=={"command_saved":{"events":1,"creators":1},"credit_pack_purchased":{"events":1,"creators":1}}'

request 200 -H "Authorization: Bearer $readkey" -H "X-Event-ID: $(echo "$purchase"|jq -r '.events[0].event_id')" "$base/v1/provenance?family=product"
check '.origin=="cdom_business" and .fields.product_action.possible_uses==["product_analytics","same_product_offers"]'
getsignals same_product_offers
check '.signals=={"command_saved":1,"credit_pack_purchased":1}'
for usecase in personalization cross_product_offers; do
    getsignals "$usecase"
    check '.signals=={"command_saved":1}'
done
putprefs 200 '{"version":1,"wrapped":false,"product_analytics":false,"personalization":false,"same_product_offers":false,"cross_product_offers":false}'
request 403 -H "Authorization: Bearer $readkey" -H "$header" "$wrap"
getsignals same_product_offers
check '.signals=={}'
post 409 "$(batch "$visit")"
post 409 "$(batch "$tts")"
record 409 "$GROWTH_PRODUCT_KEY" product "$dashboard"
summary
check '.visitors==0 and .active_creators==1 and .measurements.tts_characters==61 and .product_actions=={}'
request 404 -H "Authorization: Bearer $readkey" -H "X-Event-ID: $(echo "$tts"|jq -r .event_id)" "$base/v1/provenance"
putprefs 200 "$(echo "$grant"|jq '.version=2')"
getsignals same_product_offers
check '.signals=={}'
echo 'Verified role isolation, provenance, offer scopes, opt-out and regrant'
for key in "$writekey" "$readkey"; do
    request 401 -X DELETE -H "Authorization: Bearer $key" -H "X-Creator-Ref: $creator" "$base/v1/creator"
done
request 400 -X DELETE -H "Authorization: Bearer $GROWTH_ERASE_KEY" "$base/v1/creator"
for attempt in 1 2; do
    request 200 -X DELETE -H "Authorization: Bearer $GROWTH_ERASE_KEY" -H "X-Creator-Ref: $creator" "$base/v1/creator"
    check '.erased==true'
done
post 409 "$(batch "$visit")"
post 409 "$(batch "$mod")"
summary
check '.visitors==0 and .active_creators==1 and .samples.events==3 and .measurements.tts_characters==61 and (.measurements.moderation|length)==0'
request 200 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $creator" "$wrap"
check '.uses==0 and .identified_streams==0 and .measurements.stream_seconds==0 and (.measurements.moderation|length)==0'
request 200 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $other" "$wrap"
check '.uses==3 and .identified_streams==1 and .measurements.tts_characters==50'
record 409 "$GROWTH_PRODUCT_KEY" product "$dashboard"
putprefs 409 "$grant"
getsignals same_product_offers
check '.signals=={}'
echo 'Verified typed units, action categories, duplicate stream ends, creator erasure and delayed retries'
# A creator with two Twitch channels, a bot, and a Kick channel sharing the
# numeric platform ID, plus registration, setup, successful use and returns.
enroll=$(jq -nc --argjson now "$(date -u +%s)" '
 def at($n): (($now - (35-$n)*86400)|todateiso8601);
 def owner: {creator_ref:("9"*64)};
 def twitch: owner+{platform:"twitch", channel_ref:("7"*64)};
 def auth: twitch+{type:"account_authorized",account_role:"broadcaster",occurred_at:at(2)};
 {events:([
 {type:"visit",anon_ref:("9"*64),source:"referral",occurred_at:at(0)},
 {type:"registration_started",anon_ref:("9"*64),occurred_at:at(0)},
 owner+{type:"signup",occurred_at:at(1)},
 owner+{type:"link",anon_ref:("9"*64),occurred_at:at(1)},
 auth,auth+{channel_ref:("6"*64)},auth+{account_role:"bot",channel_ref:("5"*64)},auth+{platform:"kick"},
 twitch+{type:"feature_configured",module:"commands",occurred_at:at(3)},
 twitch+{type:"module_used",module:"commands",scope:"authorized",occurred_at:at(4)},
 owner+{type:"dashboard_return",occurred_at:at(8)},owner+{type:"dashboard_return",occurred_at:at(31)}
 ]|to_entries|map(.value+{event_id:(("8"*30)+("0"+(.key|tostring))[-2:])}))}')
post 400 "$(echo "$enroll"|jq '.events[4].account_role="owner"')"
post 200 "$enroll"
check '.accepted==12'
post 200 "$enroll"
check '.deduplicated==12'
request 200 -H "Authorization: Bearer $readkey" "$base/v1/summary?days=60"
check '.enrollment | .signups_after_start==1 and .authorized_creators==1 and .broadcasters.twitch=={accounts:2,creators:1} and .broadcasters.kick.accounts==1 and .first_configuration_creators==1 and .first_execution_creators==1 and .d7.rate==1 and .d30.rate==1'
request 401 -H "Authorization: Bearer $writekey" "$base/v1/ecosystem"
request 400 -H "Authorization: Bearer $readkey" "$base/v1/ecosystem?days=1"
metrics=$(jq -nc --arg at "$(date -u +%FT%TZ)" '
 def context: {creator_ref:("9"*64),platform:"twitch",scope:"authorized",channel_ref:("7"*64),stream_ref:("a"*64),occurred_at:$at};
 {events:[context+{event_id:("f1"*16),type:"module_used",module:"ai"},
 context+{event_id:("f2"*16),type:"module_metric",module:"ai",metric:"tokens",value:3021},
 context+{event_id:("f3"*16),type:"stream_ended",stream_seconds:300}]}')
post 400 "$(echo "$metrics"|jq '.events[1].module="commands"')"
post 200 "$metrics"
check '.accepted==3'
post 200 "$metrics"
check '.deduplicated==3'
request 200 -H "Authorization: Bearer $readkey" "$base/v1/ecosystem"
check '.metrics.ai.tokens==3021 and .modules.ai.uses==1 and .active_creators_30d>=1 and .goal.active_creators==1000 and .retention.d90.rate==null and .streams.closed>=1'
# The commercial worker, dashboard delivery and runtime writers cannot read owner data.
for path in insights experiments; do
    request 401 "$base/v1/$path"
    for role in "$writekey" "$GROWTH_PRODUCT_KEY" "$GROWTH_BUSINESS_KEY"; do
        request 401 -H "Authorization: Bearer $role" "$base/v1/$path"
    done
    request 400 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $other" "$base/v1/$path"
done
for query in 'days=1' 'days=007' 'days=7&days=30' 'days=30&creator=x'; do
    request 400 -H "Authorization: Bearer $readkey" "$base/v1/insights?$query"
done
for days in 7 30 90 365; do
    request 200 -H "Authorization: Bearer $readkey" "$base/v1/insights?days=$days"
    check ".window.days==$days and (.stages|length)==6 and (.modules|length)>0 and (.coverage|length)>=5"
    check '([..|objects|keys[]|select(test("_ref$|^event_id$"))]|length)==0'
done
# This signup used commands after 3 days, then expanded to AI after 31 more days.
check 'any(.journeys[]; .first=="commands" and .second=="ai" and .creators>=1) and any(.stages[]; .stage=="activation" and .d7.converted>=1)'
check 'any(.weeks[]; .d30.eligible>=1) and any(.modules[]; .module=="commands" and .saves>=1 and .uses>=1)'
request 400 -H "Authorization: Bearer $readkey" "$base/v1/experiments?days=30"
for action in assign expose; do
    url="$base/v1/experiments/$action"
    for role in "$readkey" "$writekey"; do
        request 401 -H "Authorization: Bearer $role" -H "X-Creator-Ref: $other" -H 'Content-Type: application/json' --data '{"name":"onboarding_checklist_v1"}' "$url"
    done
    request 400 -H "Authorization: Bearer $GROWTH_PRODUCT_KEY" -H "X-Creator-Ref: $other" -H 'Content-Type: application/json' --data '{"name":"onboarding_checklist_v1","variant":"treatment"}' "$url"
    request 200 -H "Authorization: Bearer $GROWTH_PRODUCT_KEY" -H "X-Creator-Ref: $other" -H 'Content-Type: application/json' --data '{"name":"onboarding_checklist_v1"}' "$url"
    check 'has("variant") and .variant==null and .exposed==false'
done
request 200 -H "Authorization: Bearer $readkey" "$base/v1/experiments"
check '.enabled==false and (.experiments|length)>0 and all(.experiments[]; .enabled==false and .ready==false and all(.arms[];.exposed==0))'
echo 'Verified activation, journeys, mature cohort reporting, role isolation and disabled experiments'
request 200 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $(printf "%064d" 0|tr 0 9)" "$base/v1/wrap?year=$(date -u +%Y)"
check '.metrics.ai.tokens==3021 and .modules.ai==1 and .streams.closed==1 and .streams.seconds==300 and .distinct_modules>=1'
request 200 -X DELETE -H "Authorization: Bearer $GROWTH_ERASE_KEY" -H "X-Creator-Ref: $(printf "%064d" 0|tr 0 9)" "$base/v1/creator"
request 200 -H "Authorization: Bearer $readkey" "$base/v1/summary?days=60"
check '.enrollment | .registration_starts==0 and .authorized_creators==0 and .d30.rate==null'
request 200 -H "Authorization: Bearer $readkey" "$base/v1/insights?days=365"
check 'all(.journeys[]; .first!="commands" or .second!="ai")'
request 200 -H "Authorization: Bearer $readkey" "$base/v1/ecosystem"
check '.metrics.ai==null and .modules.ai.uses==0'
echo 'Verified measurements, lifecycle, streams, erasure and recap'
echo 'Verified multiple broadcasters per creator, bot exclusion, setup, activation, return cohorts and erasure'
commercial="$base/v1/commercial"
commerce_write() {
    request "$1" -H "Authorization: Bearer $GROWTH_BUSINESS_KEY" -H 'Content-Type: application/json' --data-binary "$2" "$commercial/events"
}
commerce_read() {
    request 200 -H "Authorization: Bearer $readkey" "$commercial?days=$1"
}
request 401 "$commercial"
request 401 -H "Authorization: Bearer $GROWTH_BUSINESS_KEY" "$commercial"
request 401 -H "Authorization: Bearer $writekey" -H 'Content-Type: application/json' -d '{}' "$commercial/events"
request 400 -H "Authorization: Bearer $readkey" "$commercial?days=8"
request 400 -H "Authorization: Bearer $readkey" "$commercial?days=7&days=30"
request 400 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $creator" "$commercial"
commerce_read 30
check '.events==0 and .first_event_at==null and .subscriptions.mrr_usd==null and .costs.margin==null'
owner44=$(printf '%064x' 4401)
commerce=$(jq -nc --arg ref "$owner44" --argjson now "$(date -u +%s)" '
 def at($days): (($now - ($days*86400))|todateiso8601);
 def sub: {subscription_ref:("7"*64),cadence:"yearly",period_end:at(-90)};
 {events:([
 sub+{type:"subscription_state",status:"trialing",occurred_at:at(5)},
 sub+{type:"subscription_paid",amount_cents:12000,occurred_at:at(4)},
 {type:"usage",feature:"tts",credits:100000,cost_nanos:400000000,occurred_at:at(3)},
 {type:"pack_paid",amount_cents:500,occurred_at:at(3)},
 {type:"pack_paid",amount_cents:500,occurred_at:at(1)},
 {type:"grant",kind:"pack",credits:900000,occurred_at:at(1)},
 {type:"debit",credits:500,occurred_at:at(1)}
 ]|to_entries|map(.value+{creator_ref:$ref,plan:"pro",event_id:(("ac"*15)+("0"+(.key|tostring))[-2:])}))}')
commerce_write 400 "$(echo "$commerce"|jq '.events[5].customer="private"')"
commerce_write 400 "$(echo "$commerce"|jq '.events[1].amount_cents=0')"
commerce_write 400 "$(echo "$commerce"|jq '.events[2].credits=1.5')"
commerce_write 200 "$commerce"
check '.accepted==7'
commerce_write 200 "$commerce"
check '.deduplicated==7'
commerce_write 409 "$(echo "$commerce"|jq '.events[2].credits=99')"
for days in 7 30 90 365;do
    commerce_read "$days"
    check '.events==7 and .subscriptions.mrr_usd==10 and .subscriptions.trial_conversions==1 and .subscriptions.pro==1 and .revenue.total_usd==130 and .revenue.observed_ltv_usd==130 and .credits.purchased==900000 and .credits.consumed==100000 and .credits.debited==500 and .credits.repeat_buyers==1 and .credits.avg_days_between_purchases==2 and .credits.pack_conversion_rate==1 and .segments.frequent_buyers==1 and .costs.known_usd==0.4 and ([.daily[].pack_usd]|add)==10 and ([.features[]|select(.feature=="tts")][0].credit_value_usd)==1'
    if grep -q "$owner44" /tmp/growth-body;then exit 1;fi
done
request 200 -X DELETE -H "Authorization: Bearer $GROWTH_ERASE_KEY" -H "X-Creator-Ref: $owner44" "$base/v1/creator"
commerce_read 30
check '.events==0 and .revenue.total_usd==0 and .subscriptions.active_paid==0'
commerce_write 409 "$commerce"
echo 'Verified commercial lifecycle, gross receipts, costs, repeat packs, role isolation, erasure and deduplication'
# A private creator report with simultaneous Twitch/Kick streams, a quiet
# enabled channel, a disabled observation and a stream of unknown status.
owner46=$(printf '%064x' 4601)
engagement="$base/v1/engagement"
private_report() {
    request 200 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $owner46" "$engagement?days=$1"
}
request 401 "$engagement"
request 401 -H "Authorization: Bearer $writekey" "$engagement"
request 400 -H "Authorization: Bearer $readkey" "$engagement?days=14"
request 400 -H "Authorization: Bearer $readkey" "$engagement?creator_ref=x"
request 400 -H "Authorization: Bearer $readkey" -H 'X-Creator-Ref: bad' "$engagement"
private_report 30
check '.totals.streams==0 and .totals.coverage==null and .totals.uses_per_hour==null'
sessions=$(jq -nc --arg ref "$owner46" --argjson now "$(date -u +%s)" '
 def event($platform;$stream;$time): {platform:$platform,channel_ref:("e4"*32),creator_ref:$ref,stream_ref:($stream*64),occurred_at:(($now-$time)|todateiso8601)};
 def sight($platform;$stream;$time;$state): event($platform;$stream;$time)+{type:"stream_observed",bot_state:$state};
 def activity($platform;$stream;$time;$module): event($platform;$stream;$time)+{type:"module_used",scope:"authorized",module:$module,count:3};
 def closed($platform;$stream;$time): event($platform;$stream;$time)+{type:"stream_ended",scope:"authorized",stream_seconds:3600};
 {events:([sight("twitch";"1";7100;"enabled"),sight("kick";"2";4900;"enabled"),sight("kick";"2";4850;"enabled"),
   activity("twitch";"1";4000;"commands"),activity("kick";"2";3000;"tts")+{tts_characters:85,credits_spent:9},
   closed("twitch";"1";3600),closed("kick";"2";1800),sight("twitch";"3";1500;"enabled"),
   sight("twitch";"4";1000;"disabled"),sight("twitch";"5";200;"unknown")]
   |to_entries|map(.value+{event_id:("46"*15+("0"+(.key|tostring))[-2:])}))}')
post 400 "$(echo "$sessions" |jq '.events[0].bot_state="other"')"
post 400 "$(echo "$sessions" |jq '.events[1].scope="authorized"')"
post 200 "$sessions"
check '.accepted==10'
post 200 "$sessions"
check '.deduplicated==10'
post 409 "$(echo "$sessions"|jq '.events[0].bot_state="disabled"')"
request 200 -H "Authorization: Bearer $readkey" "$engagement?days=30"
check '.totals.streams>=5 and .active_creators>=1 and .totals.streams==(.totals.used+.totals.quiet_enabled+.totals.disabled+.totals.unknown)'
for window in 7 30 90 365;do
    private_report "$window"
    check '.totals|.creators==1 and .channels==2 and .streams==5 and .used==2 and .quiet_enabled==1 and .disabled==1 and .unknown==1 and .coverage==0.6 and .use_rate==0.4'
    check '.repeat.eligible==1 and .repeat.returned==0 and .repeat.rate==0'
    check '.totals|.closed==2 and .seconds==5400 and .covered_seconds==5400 and .timed_uses==6 and .uses_per_hour==4 and .repeated_creators==0 and .longest_streak==1'
    check '.active_creators==1 and .depth.adopting==1 and .platforms.kick.used==1 and .platforms.twitch.used==1 and .modules.commands.uses==3 and .measurements.tts_characters==85 and .measurements.tts_credits_spent==9 and ([.daily[].seconds]|add)==5400'
    check '([..|objects|keys[]|select(test("_ref$|^event_id$"))]|length)==0'
done
# The creator key is private to the API. Only the authenticated read role
# may join these values. Replay consent has its own version and retention.
request 401 -H "Authorization: Bearer $writekey" "$base/v1/creators"
request 400 -H "Authorization: Bearer $readkey" -H "X-Creator-Ref: $owner46" "$base/v1/creators"
request 400 -H "Authorization: Bearer $readkey" "$base/v1/creators?days=14"
request 200 -H "Authorization: Bearer $readkey" "$base/v1/creators?days=7"
check "any(.creators[]; .creator_ref==\"$owner46\" and .active and .streams==5 and .used==2 and .seconds==5400 and .live_modules.commands==3 and .modules.tts==3 and .uses==6 and .longest_streak==1)"
check 'all(.creators[]; (has("name") or has("channel_ref") or has("stream_ref"))|not)'
pref_auth="Authorization: Bearer $GROWTH_PREFERENCES_KEY"
header="X-Creator-Ref: $owner46"
choice="$base/v1/replay/preference"
recording=73cc361c-04d6-4bad-8896-b3ac67782222
request 401 -H "Authorization: Bearer $readkey" -H "$header" "$choice"
request 200 -H "$pref_auth" -H "$header" "$choice"
check '.enabled==false and .version==0'
request 200 -X PUT -H "$pref_auth" -H "$header" -H 'Content-Type: application/json' --data-binary '{"enabled":true,"version":0}' "$choice"
check '.enabled==true and .version==1'
capture=$(jq -nc --arg session "$recording" '{session:$session,version:1,frames:[{seq:0,ms:0,page:"commands",kind:"open",width:390,height:844,x:0,y:0,scroll:0,boxes:[{role:"save",x:40,y:100,w:320,h:85}]}]}')
send_replay() {
    request "$1" -H "$pref_auth" -H "$header" -H 'Content-Type: application/json' --data-binary "$2" "$base/v1/replay"
}
send_replay 400 "$(echo "$capture"|jq '.frames[0].boxes[0].label="hidden input"')"
send_replay 204 "$capture"
request 401 -H "$pref_auth" "$base/v1/replays"
request 200 -H "Authorization: Bearer $readkey" -H "$header" "$base/v1/replays"
check ".sessions|length==1 and .[0].id==\"$recording\" and .[0].creator_ref==\"$owner46\" and (.[0]|has(\"frames\")|not)"
request 200 -H "Authorization: Bearer $readkey" "$base/v1/replays/$recording"
check '.frames[0].boxes[0].role=="save" and .frame_count==1'
# Creator health and individual timeline are separate, strictly scoped reads.
health="$base/v1/creator-health"
timeline="$base/v1/creator-timeline"
request 401 -H "$pref_auth" "$health"
request 400 -H "Authorization: Bearer $readkey" -H "$header" "$health"
request 200 -H "Authorization: Bearer $readkey" "$health?days=7"
check "any(.creators[]; .creator_ref==\"$owner46\" and .current.streams==5 and .current.used==2 and .current.modules.commands==3 and .current.active and .first_stream==\"no_setup\")"
# A setup preceding the same-channel stream drives the first-stream result.
post 200 "$(echo "$sessions" | jq -c '{events:[.events[0] | del(.bot_state,.stream_ref) |
    .type="feature_configured" | .module="commands" | .event_id=("51"*16) |
    .occurred_at=(.occurred_at|fromdateiso8601 - 600|todateiso8601)]}')"
request 200 -H "Authorization: Bearer $readkey" "$health?days=7"
check "any(.creators[]; .creator_ref==\"$owner46\" and .setup_module==\"commands\" and .first_stream==\"used\" and .setup_used)"
request 401 -H "$pref_auth" -H "$header" "$timeline"
request 400 -H "Authorization: Bearer $readkey" "$timeline"
request 400 -H "Authorization: Bearer $readkey" -H "$header" -H "$header" "$timeline"
request 200 -H "Authorization: Bearer $readkey" -H "$header" "$timeline?days=30"
check "any(.events[]; .kind==\"replay\" and .session==\"$recording\")"
check '([.events[] | select(.kind=="stream")] | length)==5 and any(.events[]; .modules.commands==3 and .state=="used")'
check '([..|objects|keys[]|select(test("_ref$|^event_id$|^frames$"))]|length)==0'
putprefs 200 '{"version":0,"wrapped":false,"product_analytics":false,"personalization":false,"same_product_offers":false,"cross_product_offers":false}'
request 404 -H "Authorization: Bearer $readkey" "$base/v1/replays/$recording"
request 200 -H "$pref_auth" -H "$header" "$choice"
check '.enabled==false and .version>1'
request 200 -H "Authorization: Bearer $readkey" "$base/v1/creators"
check "all(.creators[]; .creator_ref!=\"$owner46\")"
request 200 -H "Authorization: Bearer $readkey" -H "$header" "$timeline"
check '.events==[] and .truncated==false'
request 200 -H "Authorization: Bearer $readkey" "$health"
check "all(.creators[]; .creator_ref!=\"$owner46\")"
echo 'Verified creator health, timeline, opt-out and replay visibility'
echo 'Verified private creator rollups, consent, masked replay and product opt-out'
request 200 -X DELETE -H "Authorization: Bearer $GROWTH_ERASE_KEY" -H "X-Creator-Ref: $owner46" "$base/v1/creator"
request 200 -H "Authorization: Bearer $readkey" -H "$header" "$timeline"
check '.events==[]'
request 200 -H "Authorization: Bearer $readkey" "$health"
check "all(.creators[]; .creator_ref!=\"$owner46\")"
private_report 30
check '.totals.streams==0 and .active_creators==0'
post 409 "$sessions"
echo 'Verified stream states, deduplication, overlapping platforms, hourly activity, erasure and replay'
if [ -x /tmp/saas-fixtures/growth.test ]; then
    /tmp/saas-fixtures/growth.test -test.v -test.run '^Test(AnnualPostgres|Store)'
fi
# Optional isolated integration fixture: compiled client, test driver and its own Node runtime.
fixture=/tmp/saas-fixtures
if [ -f "$fixture/client/integration.mjs" ]; then
    if [ -f "$fixture/client/node_modules/mongodb/package.json" ]; then
        export GROWTH_OUTBOX_TEST_MONGO_URI=mongodb://mongo:27017/growth_outbox_test
        "$fixture/runtime/ld-linux-x86-64.so.2" --library-path "$fixture/runtime" "$fixture/runtime/node" "$fixture/client/outbox.test.js"
    fi
    "$fixture/runtime/ld-linux-x86-64.so.2" --library-path "$fixture/runtime" "$fixture/runtime/node" "$fixture/client/integration.mjs"
fi
