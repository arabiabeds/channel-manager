import type { Config } from "tailwindcss";

// Every colour, face, size and radius goes through a token declared in src/styles/tokens.css.
// The default palette and type scale are replaced, not extended, so no literal value can leak in
// and both modes follow from the tokens alone.
const token = (name: string) => `var(--color-${name})`;

const colors = {
  transparent: "transparent",
  current: "currentColor",
  paper: token("paper"),
  "paper-2": token("paper-2"),
  "paper-3": token("paper-3"),
  raised: token("raised"),
  hover: token("hover"),
  field: token("field"),
  ink: token("ink"),
  "ink-2": token("ink-2"),
  muted: token("muted"),
  rule: token("rule"),
  "rule-2": token("rule-2"),
  edge: token("edge"),
  accent: token("accent"),
  "accent-strong": token("accent-strong"),
  "accent-ink": token("accent-ink"),
  "accent-soft": token("accent-soft"),
  warn: token("warn"),
  "warn-soft": token("warn-soft"),
  cool: token("cool"),
  "cool-soft": token("cool-soft"),
  ok: token("ok"),
  "ok-soft": token("ok-soft"),
  bad: token("bad"),
  "bad-soft": token("bad-soft"),
  focus: token("focus"),
  error: token("error"),
  success: token("success"),
  rail: token("rail"),
  "rail-2": token("rail-2"),
  "rail-ink": token("rail-ink"),
  "rail-muted": token("rail-muted"),
  "rail-rule": token("rail-rule"),
  signal: token("signal"),
};

// The accent fill is too dark to read as text on the dark ground, so wherever the accent
// is drawn as a glyph or a line (text, underline, border, ring) it takes the text step.
const accentAsLine = { ...colors, accent: token("accent-text") };

export default {
  content: ["./index.html", "./src/**/*.{ts,tsx}"],
  corePlugins: { preflight: false },
  theme: {
    colors,
    textColor: accentAsLine,
    borderColor: { ...accentAsLine, DEFAULT: token("rule") },
    textDecorationColor: accentAsLine,
    outlineColor: accentAsLine,
    ringColor: accentAsLine,
    fontFamily: {
      sans: "var(--font-body)",
      mono: "var(--font-outlier)",
    },
    // 13 / 15 / 17 / 20 / 23 / 26 / 30px. `sm` is the UI text size; nothing sits under `xs`.
    fontSize: {
      xs: ["var(--text-xs)", { lineHeight: "1.45" }],
      sm: ["var(--text-sm)", { lineHeight: "1.5" }],
      base: ["var(--text-md)", { lineHeight: "1.4" }],
      lg: ["var(--text-lg)", { lineHeight: "1.3" }],
      xl: ["var(--text-xl)", { lineHeight: "1.25" }],
      "2xl": ["var(--text-2xl)", { lineHeight: "1.15" }],
      "3xl": ["var(--text-3xl)", { lineHeight: "1.1" }],
    },
    borderRadius: {
      none: "0",
      sm: "var(--radius-xs)",
      DEFAULT: "var(--radius-input)",
      card: "var(--radius-card)",
      full: "var(--radius-pill)",
    },
    extend: {
      transitionDuration: { micro: "120ms", short: "220ms" },
    },
  },
} satisfies Config;
