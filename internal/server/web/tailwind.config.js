/** @type {import('tailwindcss').Config} */
export default {
  content: ["./index.html", "./src/**/*.{ts,tsx}"],
  theme: {
    extend: {
      colors: {
        // app chrome
        ink: {
          950: "#0d0d0f",
          900: "#131316",
          850: "#17171a",
          800: "#1b1b1f",
          750: "#202024",
          700: "#26262b",
          600: "#2e2e34",
          500: "#3a3a41",
        },
        txt: {
          hi: "#ececee",
          mid: "#b4b4bc",
          lo: "#8b8b94",
          faint: "#6b6b74",
        },
        // severity
        crit: "#f16a5f",
        major: "#f59e0b",
        minor: "#eab308",
        trivial: "#8b8b94",
        // accents
        acc: {
          green: "#3fb970",
          greenDim: "#1d3a2a",
          teal: "#5eead4",
          blue: "#60a5fa",
          orange: "#fb923c",
        },
        diff: {
          addBg: "#12271a",
          addBgStrong: "#163020",
          addBar: "#3fb970",
          addTxt: "#7ee2a8",
          delBg: "#2b1618",
          delBgStrong: "#34191c",
          delBar: "#e5534b",
          delTxt: "#f1998f",
          hunk: "#1e1e23",
        },
      },
      fontFamily: {
        sans: [
          "Inter",
          "-apple-system",
          "BlinkMacSystemFont",
          "Segoe UI",
          "Roboto",
          "Helvetica Neue",
          "Arial",
          "sans-serif",
        ],
        mono: [
          "ui-monospace",
          "SFMono-Regular",
          "Menlo",
          "Monaco",
          "Consolas",
          "Liberation Mono",
          "monospace",
        ],
      },
      fontSize: {
        "2xs": ["0.6875rem", { lineHeight: "1rem" }],
      },
      boxShadow: {
        pop: "0 8px 30px rgba(0,0,0,0.55), 0 0 0 1px rgba(255,255,255,0.04)",
        float: "0 12px 40px rgba(0,0,0,0.6)",
        glowRed: "0 0 0 1px rgba(241,106,95,0.35), 0 0 34px rgba(241,106,95,0.16)",
      },
      keyframes: {
        shimmer: {
          "0%": { opacity: "0.55" },
          "50%": { opacity: "1" },
          "100%": { opacity: "0.55" },
        },
        popIn: {
          "0%": { opacity: "0", transform: "translateY(4px) scale(0.98)" },
          "100%": { opacity: "1", transform: "translateY(0) scale(1)" },
        },
      },
      animation: {
        shimmer: "shimmer 1.6s ease-in-out infinite",
        popIn: "popIn 120ms ease-out",
      },
    },
  },
  plugins: [],
};
