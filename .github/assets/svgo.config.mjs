// npx svgo@4 --config svgo.config.mjs *.svg
// Only the numeric and path clean-ups run: the animations, ids, <title>/<desc>
// and the reduced-motion rule must survive, and the files stay hand-editable.
export default {
  js2svg: { pretty: true, indent: 1, eol: "lf", finalNewline: true },
  plugins: ["cleanupNumericValues", "convertPathData", "cleanupAttrs", "removeComments"],
};
