#!/bin/sh
set -eu
pack=${1:?missing pack title}

# Mirror the second half so even samples at the same point in each loop differ.
for filter in null hflip; do
  ffmpeg -nostdin -v error -y -f lavfi -i testsrc=size=1280x720:rate=8 \
    -f lavfi -i sine=frequency=440:sample_rate=44100 -t 30 -vf "$filter" \
    -pix_fmt yuv420p -c:v libx264 -threads 3 -preset ultrafast -b:v 160k -g 32 \
    -c:a aac -b:a 48k -metadata:s:a:0 language=eng "$filter.mkv"
  for i in $(seq 55); do echo "file $filter.mkv"; done
done > episode.txt

for i in 01 02 03 04 05 06 07 08 09 10; do
  episode=$(echo "$pack" | sed "s/\.S02\./.S02E$i./")
  ffmpeg -nostdin -v error -y -f concat -i episode.txt -t 3300 -c copy \
    -metadata title="Lab $i" "$episode.mkv"
done
rm null.mkv hflip.mkv episode.txt
