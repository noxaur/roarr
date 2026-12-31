import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Resvg } from "@resvg/resvg-js";
import sharp from "sharp";

const sections = ["Library", "Shows", "Movies", "Search", "Downloads", "Requests", "Admin", "Account"];
const navigation = ["Search", "Library", "Downloads", "Requests", "Admin", "Account"];
const columns = 4;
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
if (!single && (width !== columns * cell || ![2 * cell, 2104].includes(height))) {
  throw new Error("Expected a 552 × 552 patch, a 2208 × 1104 sprite sheet or the 2208 × 2104 master.");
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
    box.x = (slot % columns) * cell;
    box.y = Math.floor(slot / columns) * cell;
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
    // Cap the decoded image at 3× the largest icon so it won't delay the first frame.
    const size = 56 * 3;
    const tiles = [];
    for (const [index, name] of navigation.entries()) {
      console.log(name);
      const input = await patch(sections.indexOf(name)).resize(size, size).png().toBuffer();
      tiles.push({ input, left: (index % 3) * size, top: Math.floor(index / 3) * size });
    }
    await sharp({ create: { width: size * 3, height: size * 2, channels: 4, background: "#00000000" } })
      .composite(tiles)
      .webp({ quality: 88, alphaQuality: 100, effort: 5, smartSubsample: true })
      .toFile(output);
  } else {
    await patch(single ? 0 : sections.indexOf(section)).png().toFile(output);
  }
} finally {
  rmSync(temp, { recursive: true, force: true });
}
