#!/usr/bin/env bash
# Turn raw exports (renders/raw/, written by bake_web.py) into the compressed GLBs the site serves:
# smaller textures plus meshopt geometry, which three's GLTFLoader decodes with MeshoptDecoder.
# The raw files stay, so sizes and quality can be tuned again without another bake.
#   ./optimize.sh dark_mage.glb rage_knight.glb
set -euo pipefail
cd "$(dirname "$0")"
out=../../public/assets/duel3d
gltf() { npx -y @gltf-transform/cli@4.5.1 "$@" >/dev/null; }
for f in "$@"; do
  tmp="renders/raw/tmp_$f"
  if [ "$f" = duel_arena.glb ]; then
    gltf webp "renders/raw/$f" "$tmp" --quality 88
    level=medium # its seed and sway attributes must stay exact
  else
    # A fighter is about 450 px tall on stage: half size is enough for glow and surface maps.
    # The colour map stays full size to keep every painted line sharp.
    gltf resize "renders/raw/$f" "$tmp" --pattern '*_{emit,orm,normal}' --width 1024 --height 1024
    gltf webp "$tmp" "$tmp" --quality 80
    level=high
  fi
  gltf meshopt "$tmp" "$out/$f" --level "$level"
  rm "$tmp"
  printf '%-18s %6s KB\n' "$f" "$(( $(stat -c%s "$out/$f") / 1024 ))"
done
