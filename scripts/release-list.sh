#!/bin/sh
#
# release-list.sh FOLDER: prints the images of a version as a Markdown table: the address,
# and the download for each type of computer. FOLDER is the folder that release.sh wrote.
set -eu
tree="$1/tree"

mb() { awk -v a="$1" -v i="$2" '$1 == a && $2 == i { n += $4 } END { printf "%.0f MB", n / 1000000 }' "$tree/layers.txt"; }
echo "## Groundcrew $(sed -n 's/^GC_VERSION=//p' "$tree/images.env")"
echo
echo "| Image | amd64 | arm64 |"
echo "|---|---|---|"
awk '{ print $2 }' "$tree/layers.txt" | sort -u | while IFS= read -r image; do
  echo "| \`$image\` | $(mb amd64 "$image") | $(mb arm64 "$image") |"
done
echo
echo "The setup image: \`$(sed -n 's/^GC_SETUP_IMAGE=//p' "$1/release.env")\`"
