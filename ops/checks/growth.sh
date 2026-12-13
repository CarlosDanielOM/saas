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
if [ -x /tmp/saas-fixtures/growth.test ]; then
    /tmp/saas-fixtures/growth.test -test.v -test.run '^Test(AnnualPostgres|Store)'
fi
