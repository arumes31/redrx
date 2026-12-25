# README visuals

| File | Shows | Size |
|---|---|---|
| `banner-{dark,light}.svg` | Name, tagline and chain-link mark | 1280 × 320 |
| `features-{dark,light}.svg` | Six feature cards | 840 × 410 |
| `how-it-works-{dark,light}.svg` | Three steps from URL to redirect | 840 × 232 |

GitHub shows them through `<picture>`, which picks the file for the reader's theme. `../social-preview.png` (1280 × 640) is the link preview. Upload a new one under Settings > General > Social preview.

## Edit an SVG

The dark files are the source. Edit them by hand, then derive the light files by swapping the palette, from this directory:

```bash
for name in banner features how-it-works; do
  sed -e 's/#0b1120/#f7faff/g; s/#1d2947/#dce6f5/g; s/#0e1526/#f2f6fc/g; s/#ff9186/#b32639/g; s/#4c6cc4/#7f9be6/g' \
      -e 's/#f3f6fb/#101726/g; s/#c3cde0/#33415a/g; s/#a7b3c9/#41506a/g; s/#111a2c/#ffffff/g; s/#2b3853/#cbd6e6/g' \
      "$name-dark.svg" > "$name-light.svg"
done
npx svgo@4 --config svgo.config.mjs *.svg
```

Keep these rules, because GitHub loads the files through `<img>`:

- No scripts, external fonts or external images. Text uses the system font stack.
- Animate only `opacity`, `transform` and `stroke-dashoffset`. Intros play once, and loops take 4 to 12 seconds.
- Keep the `prefers-reduced-motion` rule. The drawing must be complete with every animation off.
- Text must be readable at 360 px wide: at least 25 units high in an 840-unit drawing.
- Check both themes, reduced motion and a phone width in a browser before you commit.

## Record a demo

There is no demo recording yet. To make one, run Redrx locally with `REDRX_DEBUG=true`, then record a short session with Playwright. In an empty directory outside this repository, run `npm init -y && npm install playwright && npx playwright install chromium` and save this as `demo.mjs`:

```js
import { chromium } from "playwright";

const size = { width: 1280, height: 720 };
const browser = await chromium.launch();
const context = await browser.newContext({
  viewport: size,
  colorScheme: "dark",
  recordVideo: { dir: "video", size },
});
const page = await context.newPage();
await page.goto("http://localhost:5000");
await page.locator("#long_url").pressSequentially("https://example.com/a/long/path", { delay: 40 });
await page.locator("#shortenSubmit").click();
await page.locator("#shortUrlValue").waitFor();
await page.waitForTimeout(2000);
await context.close(); // writes the video
await browser.close();
```

Run `node demo.mjs`, then convert the recording:

```bash
# MP4 for a GitHub attachment
ffmpeg -i video/*.webm -c:v libx264 -pix_fmt yuv420p -movflags +faststart demo.mp4
# Animated WebP as the fallback in this directory; keep it under 1 MB
ffmpeg -i video/*.webm -vf "fps=12,scale=960:-1:flags=lanczos" -loop 0 -quality 70 demo.webp
# GIF, if WebP is not an option
ffmpeg -i video/*.webm -vf "fps=10,scale=800:-1:flags=lanczos,split[a][b];[a]palettegen[p];[b][p]paletteuse" -loop 0 demo.gif
```

GitHub plays an MP4 only from its own attachment host. Drag the file into an issue comment, copy the `https://github.com/user-attachments/...` link, and put it on its own line in the README. Mobile apps and mirrors do not play it, so commit the WebP or GIF here and show it next to the link.
