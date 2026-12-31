import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Resvg } from "@resvg/resvg-js";
import sharp from "sharp";

const sections = ["Library", "Shows", "Movies", "Downloads", "Requests", "Admin"];
const cell = 552;
const [source, output, section] = process.argv.slice(2);
if (!source?.endsWith(".svg") || !/\.(png|webp)$/.test(output) || process.argv.length > 5) {
  throw new Error("Usage: node render.mjs sheet.svg sprite.webp | sheet.svg patch.png SECTION | variation.svg patch.png");
}

const sprite = output.endsWith(".webp");
const svg = readFileSync(source);
const options = { font: { loadSystemFonts: false } };
const { width, height } = new Resvg(svg, options);
const single = width === cell && height === cell;
if (!single && (width !== 3 * cell || ![2 * cell, 2104].includes(height))) {
  throw new Error("Expected a 552 × 552 patch, a 1656 × 1104 sprite sheet or the 1656 × 2104 master.");
}
if (single && sprite) throw new Error("Use PNG for an individual patch.");
if (single || sprite) {
  if (section !== undefined) throw new Error("A section only applies when exporting one PNG from a sheet.");
} else if (!sections.includes(section)) {
  throw new Error("Choose a section for the PNG: " + sections.join(", "));
}

const temp = mkdtempSync(join(tmpdir(), "chill-lion-"));
const weave = join(temp, "weave");

function patch(slot) {
  const art = new Resvg(svg, { ...options, fitTo: { mode: "zoom", value: sprite ? 2 : 4 } });
  if (!single) {
    // resvg needs a native bounding box. Crop before rasterising so every cell
    // uses the same local coordinates as an individual patch.
    const box = art.getBBox();
    if (!box) throw new Error("Empty sheet");
    box.x = (slot % 3) * cell;
    box.y = Math.floor(slot / 3) * cell;
    box.width = box.height = cell;
    art.cropByBBox(box);
  }
  const image = art.render();
  const pixels = execFileSync(weave, [String(image.width), String(slot)], {
    input: image.pixels,
    maxBuffer: image.width * image.height * 4,
  });
  return sharp(pixels, { raw: { width: image.width, height: image.height, channels: 4 } });
}

try {
  execFileSync(process.env.CXX || "c++", ["-std=c++17", "-O3", join(import.meta.dirname, "weave.cpp"), "-o", weave]);
  if (sprite) {
    const tiles = [];
    for (const slot of sections.keys()) {
      console.log(sections[slot]);
      // Calm the thread grain before the browser scales each icon to 56 or 36 px.
      const input = await patch(slot).resize(cell, cell).blur(1.65).png().toBuffer();
      tiles.push({ input, left: (slot % 3) * cell, top: Math.floor(slot / 3) * cell });
    }
    await sharp({ create: { width: cell * 3, height: cell * 2, channels: 4, background: "#00000000" } })
      .composite(tiles)
      .webp({ quality: 88, alphaQuality: 100, effort: 5, smartSubsample: true })
      .toFile(output);
  } else {
    await patch(single ? 0 : sections.indexOf(section)).png().toFile(output);
  }
} finally {
  rmSync(temp, { recursive: true, force: true });
}
