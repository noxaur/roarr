---
name: mascot
description: Use when drawing a Chill Lion variation, checking a pose or exporting roarr’s navigation patches.
---

# Make a Chill Lion patch

Read the [character sheet notes](../../../docs/mascot/README.md). Work on a copy of [the master](../../../docs/mascot/chill-lion.svg) outside the checkout until a variation is chosen. The optional exporter uses Node 22+, npm and a C++17 compiler (`c++` or `CXX`). Run these commands from the repository root.

```sh
kit=docs/mascot
work=$(mktemp -d)
npm ci --prefix "$kit"
cp "$kit/chill-lion.svg" "$work/sheet.svg"
```

For a new sidebar pose, keep its cell and reuse the nearest angle. Change the prop and the parts touching it. Toggle **Guides** to check the gaze, wrist, toe direction and weight on the contact surface. Hide the guides for export. Keep the flat drawing on a transparent background with at least 20 units clear on every side. All parts must join into one patch once bound.

Export one section by its exact name or the full sprite. The master keeps Shows and Movies as individual exports. The sprite packs the five current sections and the account portrait into two rows of three.

```sh
node "$kit/render.mjs" "$work/sheet.svg" "$work/requests.png" Requests
node "$kit/render.mjs" "$work/sheet.svg" "$work/nav-lions.webp"
```

## Start without a prop

This optional Python 3 snippet lifts the seated lion and all shared parts into an editable 552 × 552 SVG. Add the new prop to the group in `variation.svg`, placing it behind or in front of the relevant limbs.

```sh
python3 - "$work/sheet.svg" "$work/variation.svg" <<'PY'
import sys
from xml.etree import ElementTree as svg

svg.register_namespace("", "http://www.w3.org/2000/svg")
svg.register_namespace("xlink", "http://www.w3.org/1999/xlink")
master = svg.parse(sys.argv[1])
patch = svg.Element("{http://www.w3.org/2000/svg}svg", width="552", height="552", viewBox="0 0 552 552")
patch.append(master.find("{*}defs"))
pose = svg.SubElement(patch, "g", transform="translate(72 52)")
pose.append(master.find(".//*[@id='Front-pose']"))
svg.ElementTree(patch).write(sys.argv[2])
PY
node "$kit/render.mjs" "$work/variation.svg" "$work/variation.png"
```

Inspect the outline on a dark background and the face and paws at full size. Compare all five sections at 56 and 36 px in colour and at 75% opacity in grayscale. Check the Downloads and Requests badges and the account portrait at 32 px. When shipping a sidebar change, update the master and `web/src/components/nav-lions.webp` together. Keep proof images and the compiled tool out of the repository.
