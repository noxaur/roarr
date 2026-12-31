# Chill Lion

Chill Lion is roarr’s navigation mascot. He looks as if the download finished five minutes ago and he knew it would. The prop tells you which section you’re in. The same half-lidded glance and small, crooked smile follow you from one section to the next.

<img src="../../web/src/components/nav-lions.webp" width="504" alt="Chill Lion with a magnifying glass, tapes, a parcel, a letter and a server, plus his portrait">

[Editable SVG](chill-lion.svg) · [Make a variation and export a patch](../../.agents/skills/mascot/SKILL.md)

## One character sheet

The [master drawing](chill-lion.svg) is self-contained. Its layers have names in Inkscape and its parts have SVG IDs. The shared heads, paws, legs and tail tuft live in `<defs>`. Changing a shared part changes every pose that uses it.

| Layer | What it holds |
| --- | --- |
| Navigation | Eight 552-unit squares. The television and projector drawings remain available as references for Shows and Movies. |
| Turnaround | Eight seated views at 45° intervals, starting face-on and turning towards the viewer’s right, then a resting pose. |
| Guides | Hidden overlay for both sets. Navy lines trace the skeleton, teal marks show gaze and toe direction, and red lines mark contact with the ground or a prop. |

## What makes him recognisable

**Face.** The upper lids sit almost level. In `Forward`, the pupils sit about 69 units apart, both shifted 4 units towards the viewer’s left. One corner of the mouth lifts. The cream muzzle runs all the way to the chin. The dark nose projects past the muzzle in profile. Use `Turn` for three-quarter views, `Side` for profile and `Opposite-turn` or `Opposite-side` for the other direction. Keep each head’s ears, eyes, muzzle and mane together.

**Weight.** In the local coordinates of the seated front view, the crown is near 0, the eyes near 102 and the chin near 194. The hind paws land at 406 and the front paws at 448. That difference gives the chest depth. Follow the shoulder under the mane through the elbow to a tapered wrist. The broad front paw spans about 70 units. Its rounded toe divisions follow the paw’s direction. The lion’s right forepaw has the cream marking, on the viewer’s left when he faces us.

**Silhouette.** Preserve the angular mane, visible curve of the back and pointed `Brush` at the end of the tail. Show depth with overlap and darker far limbs. The short cream seam at the resting elbow separates two touching shapes. The exporter adds the entire outer binding.

| Thread | Colours |
| --- | --- |
| Mane, contours and shadow | `#201E28` · `#75241E` · `#AF311B` |
| Orange, ochre, gold and highlights | `#F95B18` · `#EF8C1D` · `#FFB526` · `#FFD56C` |
| Muzzle and paw | `#FFF0C6` |
| Raised seam and binding | `#FFE6A7` |
| Cool accents on props | `#345065` · `#567F91` · `#93B9BD` |

## How the poses fit the navigation

The [sprite](../../web/src/components/nav-lions.webp) is one transparent 504 × 336 WebP. At three times the largest display size, the artwork stays crisp without making the browser decode the full sheet on the first frame. Both title types belong to Library, so the exporter leaves the two separate drawings out of the bundle. [NavCub](../../web/src/components/NavCub.tsx) selects the remaining cells in this order.

| Row | First | Second | Third |
| --- | --- | --- | --- |
| Top | **Search** · magnifying glass | **Library** · tapes and disc | **Downloads** · paw resting on the parcel |
| Bottom | **Requests** · envelope between chin and whisker pads | **Admin** · reclining in front of the server | **Account** · front view cropped to the mane |

The section groups follow the drawing order. For example, `Requests-back` holds the head and lower jaw, `Requests-prop` adds the letter and `Requests-top` brings the whisker pads back over its edge. That overlap makes the bite convincing even at 36 px.

Only the WebP ships with roarr. The [exporter](render.mjs) uses [weave.cpp](weave.cpp) to lay thread along each panel and bind the silhouette. Sidebar patches have a wider border and quieter texture than the 2208 × 2208 transparent artwork. This keeps the edge readable at 56 px on desktop and 36 px on phones, including the inactive grayscale state at 75% opacity. The account portrait stays in colour at 32 px.
