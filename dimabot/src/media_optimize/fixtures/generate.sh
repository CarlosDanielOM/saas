#!/bin/sh
# Run inside the disposable FFmpeg container. All inputs are generated, never downloaded.
set -eu
output=${1:?usage: generate.sh OUTPUT_DIRECTORY}
mkdir -p -- "$output"
cd -- "$output"

ff() {
    nice -n 10 ffmpeg -y -nostdin -hide_banner -loglevel error -filter_threads 2 -filter_complex_threads 2 "$@"
}
video() {
    local spec=$1
    shift
    ff -threads 4 -f lavfi -i "testsrc2=$spec" "$@"
}
h264() {
    local spec=$1
    shift
    video "$spec" -c:v libx264 -preset ultrafast -threads:v 4 -pix_fmt yuv420p "$@"
}
hevc() {
    local spec=$1
    shift
    video "$spec" -c:v libx265 -preset ultrafast -threads:v 4 -x265-params 'pools=4:frame-threads=2:log-level=error' "$@"
}

h264 'size=3840x2160:rate=60:duration=3' -b:v 24M -minrate 24M -maxrate 24M -bufsize 24M \
    -x264-params nal-hrd=cbr -movflags +faststart 4k60.mp4
h264 'size=960x540:rate=50:duration=3' -crf 26 50fps.mp4
video 'size=640x480:rate=30:duration=4' -vf 'select=not(eq(mod(n\,7)\,1)+eq(mod(n\,7)\,2))' \
    -fps_mode vfr -c:v mpeg4 -threads:v 4 -q:v 3 vfr.mp4
h264 'size=640x480:rate=30:duration=3' -crf 26 -movflags +faststart front.mp4
ff -threads 4 -display_rotation:v:0 90 -i front.mp4 -map 0:V:0 -c:v copy rotated.mov
ff -threads 4 -display_rotation:v:0 90 -i 50fps.mp4 -map 0:V:0 -c:v copy rotated-50fps.mov
hevc 'size=640x360:rate=25:duration=3' -pix_fmt yuv420p10le \
    -color_primaries bt2020 -color_trc arib-std-b67 -colorspace bt2020nc \
    -bsf:v hevc_metadata=colour_primaries=9:transfer_characteristics=18:matrix_coefficients=9 -tag:v hvc1 hlg.mp4
video 'size=720x576:rate=25:duration=3' -vf setsar=16/15 -c:v mpeg4 -threads:v 4 -q:v 4 anamorphic.mp4
ff -threads 4 -f lavfi -i 'testsrc=size=853x479:rate=25:duration=3' \
    -c:v libx264 -preset ultrafast -threads:v 4 -pix_fmt yuv444p -crf 25 odd.mp4
ff -threads 4 -i front.mp4 -c:v copy index-end.mp4
ff -threads 4 -i front.mp4 -threads 4 -f lavfi -i 'sine=frequency=550:sample_rate=48000:duration=3' \
    -c:v copy -c:a dca -strict -2 -b:a 768k non-aac.mkv
ff -threads 4 -f lavfi -i 'testsrc2=size=480x270:rate=60:duration=1' \
    -threads 4 -f lavfi -i 'sine=frequency=550:sample_rate=8000:duration=1' \
    -c:v mpeg4 -threads:v 4 -q:v 3 -c:a pcm_s16le one-second-audio.mkv
video 'size=640x360:rate=25:duration=3' -c:v mpeg4 -threads:v 4 -q:v 4 silent.mp4
video 'size=120x80:rate=1:duration=1' -frames:v 1 -c:v mjpeg -threads:v 1 art.jpg
ff -threads 4 -i non-aac.mkv -threads 4 -i art.jpg -map 1:v:0 -map 0:V:0 -map 0:a:0 -c:v copy -c:a aac \
    -disposition:v:0 attached_pic -movflags +faststart cover.mp4
hevc 'size=640x360:rate=25:duration=3' -pix_fmt yuv420p -tag:v hvc1 hevc.mp4
hevc 'size=640x360:rate=25:duration=3' -pix_fmt yuv420p -tag:v hvc1 -movflags +faststart hevc-front.mp4

alpha() {
    local rate=$1
    shift
    ff -threads 4 -f lavfi -i "testsrc=size=320x240:rate=$rate:duration=3,format=rgba,colorchannelmixer=aa=0.5" "$@"
}
alpha 25 -c:v libvpx -threads:v 4 -pix_fmt yuva420p -auto-alt-ref 0 -b:v 350k alpha-vp8.webm
alpha 25 -c:v libvpx-vp9 -threads:v 4 -pix_fmt yuva420p -auto-alt-ref 0 -b:v 350k alpha-vp9.webm
alpha 60 -c:v libvpx -threads:v 4 -pix_fmt yuva420p -auto-alt-ref 0 -b:v 350k alpha-vp8-over.webm
alpha 60 -c:v libvpx-vp9 -threads:v 4 -pix_fmt yuva420p -auto-alt-ref 0 -b:v 350k alpha-vp9-over.webm
ff -threads 4 -f lavfi -i 'testsrc=size=320x240:rate=60:duration=2' \
    -c:v libvpx-vp9 -threads:v 4 -pix_fmt yuva420p -auto-alt-ref 0 -b:v 350k opaque-alpha.webm
if ffmpeg -hide_banner -encoders 2>/dev/null | awk '$2 == "prores_ks" {found=1} END {exit !found}'; then
    alpha 25 -c:v prores_ks -threads:v 4 -profile:v 4 -pix_fmt yuva444p10le -alpha_bits 16 alpha-prores.mov
    ff -threads 4 -i alpha-prores.mov -c:v copy \
        -bsf:v prores_metadata=color_primaries=bt2020:color_trc=arib-std-b67:colorspace=bt2020nc alpha-hlg.mov
fi

ff -threads 4 -f lavfi -i 'testsrc=size=400x300:rate=11:duration=3' -threads:v 2 animated.gif
alpha 8 -c:v apng -threads:v 2 -plays 0 -f apng animated-compact.png
alpha 8 -c:v apng -threads:v 2 -compression_level 0 -plays 0 -f apng animated.png
alpha 25 -frames:v 1 -c:v png -threads:v 2 -compression_level 0 alpha.png
ff -threads 4 -f lavfi -i 'testsrc=size=320x240:rate=1,format=rgba' \
    -frames:v 1 -c:v png -threads:v 2 -compression_level 0 opaque-rgba.png
ff -threads 4 -f lavfi -i 'testsrc=size=8200x32:rate=1:duration=1' -frames:v 1 -c:v png -threads:v 2 oversized.png
alpha 8 -c:v libwebp_anim -threads:v 2 -loop 0 animated.webp
cat > disguised.mp4 <<'PLAYLIST'
#EXTM3U
#EXT-X-VERSION:3
#EXT-X-TARGETDURATION:1
#EXTINF:1.0,
http://127.0.0.1:9/no-access.ts
#EXT-X-ENDLIST
PLAYLIST
