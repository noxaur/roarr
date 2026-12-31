#include <algorithm>
#include <cmath>
#include <cstdio>
#include <random>
#include <string_view>
#include <vector>

// One flat RGBA square in, one woven patch out. All distances are in the
// original 552-unit drawing unless the variable explicitly counts pixels.
using namespace std;
using Field = vector<float>;
using Mask = vector<unsigned char>;
int width, pixels;
float scale;
inline float clip(float x) { return max(0.f, min(x, 1.f)); }
inline int limit(int x) { return min(width - 1, max(x, 0)); }
inline float sq(float x) { return x * x; }

// Each box pass transposes its result so the next one works down columns.
Field smooth(Field a, float r) {
  constexpr int iterations = 3;
  Field b(pixels);
  int rad = max(1, int(roundf(r + .02f)));
  for (int pass = 0; pass < 2 * iterations; pass++) {
    for (int j = 0; j < width; j++) {
      int u = j * width;
      double sum = 0;
      for (int x = -rad; x <= rad; x++)
        sum += a[u + limit(x)];
      for (int x = 0; x < width; x++) {
        b[j + width * x] = sum / (1 + rad * 2);
        sum += a[u + limit(x + rad + 1)] - a[u + limit(x - rad)];
      }
    }
    a.swap(b);
  }
  return a;
}

// Squared Euclidean distance transform. The lower envelope of parabolas
// gives the closest matching pixel along a row, then along a column.
Field field(const Mask &a, bool foreground) {
  Field f(pixels), g(pixels);
  for (int i = 0; i < pixels; i++)
    f[i] = (a[i] != 0) == foreground ? 0 : 1.e8;
  vector<int> v(width);
  Field z(width + 1);
  for (int j = 0; j < 2; j++) {
    for (int y = 0; y < width; y++) {
      int k = 0, u = width * y;
      z[0] = -1e10;
      z[1] = 1e10;
      v[0] = 0;
      for (int q = 1; q < width; q++) {
        float r;
        for (;;) {
          int x = v[k];
          r = ((f[u + q] - f[u + x]) / (q - x) + q + x) * .5f;
          if (r > z[k])
            break;
          k--;
        }
        v[++k] = q;
        z[k] = r;
        z[k + 1] = 1e10;
      }
      k = 0;
      for (int q = 0; q < width; q++) {
        while (z[k + 1] < q)
          k++;
        g[y + q * width] = sq(q - v[k]) + f[u + v[k]];
      }
    }
    f.swap(g);
  }
  for (float &x : f)
    x = (sqrtf(x) - .5f) / scale;
  return f;
}

// Positive inside, negative outside.
Field signedDistance(const Mask &silhouette) {
  auto d = field(silhouette, false), r = field(silhouette, true);
  for (int i = 0; i < pixels; i++)
    d[i] = d[i] - r[i];
  return d;
}

// Fill gaps enclosed by the binding, leaving the exterior transparent.
void fillHoles(Mask &a) {
  vector<int> q;
  q.reserve(pixels);
  auto search = [&](int x) {
    if (!a[x]) {
      a[x] = 2;
      q.push_back(x);
    }
  };
  search(0);
  for (size_t i = 0; i < q.size(); i++) {
    int x = q[i];
    if (x >= width)
      search(x - width);
    if (x < pixels - width)
      search(x + width);
    if (x % width)
      search(x - 1);
    if (x % width < width - 1)
      search(x + 1);
  }
  for (auto &x : a)
    x = x != 2;
}

mt19937 rng;
normal_distribution<float> unit(0, 1);

// Interpolate a grid of noise at one thread or fabric scale.
Field grain(float r) {
  int t = max(2, int(width / r + 2));
  Field a(t * t), b(pixels);
  for (float &x : a)
    x = unit(rng);
  for (int y = 0; y < width; y++)
    for (int x = 0; x < width; x++) {
      int ix = x / r, iy = y / r, j = ix + t * iy;
      float u = x / r - ix, v = y / r - iy;
      u = u * u * (3 - 2 * u);
      v = v * v * (3 - 2 * v);
      b[y * width + x] =
          (a[j] * (1 - u) + a[j + 1] * u) * (1 - v) + (a[j + t] * (1 - u) + a[j + t + 1] * u) * v;
    }
  return b;
}

int main(int argc, char **argv) {
  if (argc != 3 || (string_view(argv[1]) != "1104" && string_view(argv[1]) != "2208") ||
      string_view(argv[2]).size() != 1 || argv[2][0] < '0' || argv[2][0] > '7') {
    fputs("Expected width 1104 or 2208 and slot 0 to 7.\n", stderr);
    return 1;
  }
  bool small = string_view(argv[1]) == "1104";
  scale = small ? 2 : 4;
  width = 552 * scale;
  pixels = width * width;
  rng.seed(96 + argv[2][0] - '0');
  Mask raw(4 * pixels), silhouette(pixels), panels(pixels), stitchMask(pixels), inside(pixels),
      edge(pixels), output(pixels * 4);
  if (fread(raw.data(), 1, 4 * pixels, stdin) != size_t(4 * pixels))
    return 1;
  for (int i = 0; i < pixels; i++) {
    auto p = raw.data() + i * 4;
    silhouette[i] = p[3] > 128;
    if (silhouette[i] &&
        min({i % width, i / width, width - 1 - i % width, width - 1 - i / width}) < 20 * scale) {
      fputs("Leave 20 transparent units for the binding and hide the Guides layer.\n", stderr);
      return 1;
    }
    // Only the exact binding colour receives the raised internal stitch.
    stitchMask[i] = (p[0] == 255 && p[1] == 230 && p[2] == 167 && silhouette[i]);
    panels[i] = (p[0] / 14 + 3 * (p[1] / 14) + 7 * (p[2] / 14)) % 251;
    edge[i] =
        !silhouette[i] || i < width || panels[i - 1] != panels[i] || panels[i - width] != panels[i];
  }
  // A wider binding and quieter fibres keep the silhouette legible at 36 px.
  auto seam = smooth(signedDistance(stitchMask), .45 * scale);
  auto artDistance = smooth(signedDistance(silhouette), scale * .47);
  auto border = smooth(artDistance, 1.5 * scale);
  for (int i = 0; i < pixels; i++)
    inside[i] = border[i] > (small ? -16.5 : -12.1);
  fillHoles(inside);
  auto rimDistance = smooth(signedDistance(inside), .72 * scale);
  auto depth = smooth(field(edge, true), .45 * scale);
  auto lint = grain(scale * 1.3), yarn = grain(scale * 3.1), cloth = grain(scale * 8.2),
       cloud = grain(scale * 19);
  float charcoal[3] = {28, 24, 33}, cream[3] = {255, 230, 167};
  for (int i = width + 2; i < pixels - width - 2; i++) {
    if (rimDistance[i] < -1.5)
      continue;
    int y = i / width, x = i % width;
    float noiseX = unit(rng), noiseY = unit(rng);
    float texture = small ? .23f : 1.f;
    float dist = rimDistance[i] + texture * (lint[i] * .18f + .11f * noiseX + .07f * yarn[i]);
    float alpha = clip(dist * scale + .5f);
    if (alpha < .1)
      continue;
    // Run the binding stitches across the outline, following the local normal.
    float dx = (rimDistance[i + 1] - rimDistance[i - 1]) * scale * .5,
          dy = (rimDistance[i + width] - rimDistance[i - width]) * scale * .5;
    float side = sq(sq(dy)) / (sq(sq(dx)) + sq(sq(dy)) + 1e-5);
    float mid = small ? 7.8 : 4.85, half = small ? 4.97 : 2.92;
    float across = (dist - mid) / half;
    float stitch = clip((1 - fabsf(across)) * 3.7 + .38);
    float ribs = side * cosf(x / scale * 4.22 + rimDistance[i] * .57 + lint[i] * .24) +
                 (1 - side) * cosf(y / scale * 4.22 - rimDistance[i] * .57 + lint[i] * .24);
    float relief = (19 * cosf(across * 2.19) +
                    23 * (dy * .84 + dx * .44) * expf(-.53 * across * across) + ribs * 19) *
                   (.31 + .69 * stitch);
    float rimLight =
        texture * (noiseX * 7 + noiseY * 4 + lint[i] * 4.8 + yarn[i] * 3.1 + cloth[i] * 2.) +
        relief * (small ? .42 : 1.);
    float inner =
        clip((artDistance[i] + texture * (.18f * lint[i] + .1f * noiseY) - .19f) * scale + .5f);
    int j = limit(x + roundf(scale * texture * (noiseY * .13f - .18f * yarn[i]))) +
            width * limit(y + roundf(scale * texture * (.14f * noiseX + .23f * lint[i])));
    if (!silhouette[j])
      j = i;
    if (!silhouette[j])
      inner = 0;
    // Vary the weave direction by panel colour. Darken and bevel its edges.
    int id = panels[j];
    float angle = (id % 7) * .31f - .55f;
    auto colour = raw.data() + j * 4;
    float u =
        (x * cosf(angle) + y * sinf(angle)) / scale + .12 * yarn[i] + .11 * lint[i] + .16 * cloth[i];
    float v = (-x * sinf(angle) + y * cosf(angle)) / scale;
    float t = u * 4.66f;
    float satin = sinf(t) * 8.1f + 2.9 * cosf(t * 2) + 3.6 * cosf((v + u * .4) * 2.92);
    float tie = expf(-sq(remainderf(v * .8f + floorf(u / 1.35f) * 1.36f, 6.f)) / .092f);
    float sheen = .42f + .71f * clip((colour[0] + colour[1] + colour[2] - 64) / 210.f);
    float rise = (.47f * (depth[j + 1] - depth[j - 1]) + .82f * (depth[j + width] - depth[j - width])) *
                 scale * .5f;
    float shadow = (14 * rise - 17) * expf(-depth[j] / 2.04) + 10 * expf(-sq((depth[j] - 2.1f) / 1.48f));
    float fill = sheen * (texture * (satin + 7.6 * noiseX + 4.5 * noiseY + lint[i] * 4 + yarn[i] * 3.6 +
                                     cloth[i] * 3.6 + cloud[i] * 2.9 - tie * 10) +
                          (small ? .48 : 1) * shadow);
    if (stitchMask[j]) {
      float tx = seam[i + 1] - seam[i - 1], ty = seam[i + width] - seam[i - width];
      float weight = sq(sq(ty)) / (sq(sq(tx)) + sq(sq(ty)) + 1e-8);
      float ridges = weight * cosf(x / scale * 4.22 + y / scale * .38 + lint[i] * .24) +
                     (1 - weight) * cosf(y / scale * 4.22 - x / scale * .38 + lint[i] * .24);
      float profile = cosf(2.13 * clip(1 - seam[i] / 2.55));
      fill = texture * (noiseX * 6.1 + noiseY * 3 + lint[i] * 4.3 + yarn[i] * 2.9 + cloth[i] * 2.) +
             profile * 19 + ridges * 17 + 16 * rise;
    }
    for (int z = 0; z < 3; z++) {
      float rim = charcoal[z] + (cream[z] - charcoal[z]) * stitch + rimLight;
      output[i * 4 + z] = roundf(clamp(rim + (colour[z] + fill - rim) * inner, 0.f, 255.f));
    }
    output[i * 4 + 3] = roundf(alpha * 255);
  }
  // Keep the soft fringe attached to the continuous outline.
  Mask connected(pixels, 0);
  vector<int> queue;
  for (int i = 0; i < pixels; i++)
    if (rimDistance[i] > 22) {
      queue.push_back(i);
      connected[i] = 1;
      break;
    }
  if (queue.empty()) {
    fputs("Empty or too small for a patch.\n", stderr);
    return 1;
  }
  for (size_t k = 0; k < queue.size(); k++) {
    int i = queue[k];
    for (int j : {i - 1, i + 1, i - width, i + width})
      if (j >= 0 && j < pixels && !connected[j] && output[4 * j + 3] > 128) {
        connected[j] = 1;
        queue.push_back(j);
      }
  }
  for (int i = width + 1; i < pixels - width - 1; i++)
    if (output[4 * i + 3] && !connected[i]) {
      if (silhouette[i]) {
        fputs("Bring the parts together so the binding makes one patch.\n", stderr);
        return 1;
      }
      int gap = 3;
      for (int u = -2; u <= 2; u++)
        for (int v = -2; v <= 2; v++) {
          int q = i + u + width * v;
          if (q >= 0 && q < pixels && connected[q])
            gap = min(gap, abs(u) + abs(v));
        }
      if (gap >= 3)
        fill_n(output.data() + 4 * i, 4, 0);
      else
        output[4 * i + 3] = min(int(output[4 * i + 3]), gap == 1 ? 128 : 72);
    }
  return fwrite(output.data(), 1, pixels * 4, stdout) == size_t(pixels * 4) ? 0 : 1;
}
