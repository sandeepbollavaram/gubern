import type { Config } from "tailwindcss";

// Gubern dashboard Tailwind config. Colours come from CSS variables in
// src/index.css so the light and dark themes swap by class on <html>.
const v = (name: string) => `hsl(var(--${name}) / <alpha-value>)`;

const config: Config = {
  darkMode: "class",
  content: ["./index.html", "./src/**/*.{ts,tsx}"],
  theme: {
    extend: {
      colors: {
        border: v("border"),
        background: v("background"),
        rail: v("rail"),
        surface: v("surface"),
        "surface-2": v("surface-2"),
        "surface-3": v("surface-3"),
        "secondary-foreground": v("secondary-foreground"),
        disabled: v("disabled"),
        "brand-text": v("brand-text"),
        "warning-text": v("warning-text"),
        "code-path": v("code-path"),
        foreground: v("foreground"),
        card: v("card"),
        "card-foreground": v("card-foreground"),
        muted: v("muted"),
        "muted-foreground": v("muted-foreground"),
        accent: v("accent"),
        selected: v("selected"),
        primary: v("primary"),
        "primary-foreground": v("primary-foreground"),
        success: v("success"),
        warning: v("warning"),
        danger: v("danger"),
        ai: v("ai"),
        "ai-foreground": v("ai-foreground"),
        ring: v("ring"),
      },
      fontFamily: {
        sans: ['"Fira Sans"', "ui-sans-serif", "system-ui", "sans-serif"],
        mono: ['"Fira Code"', "ui-monospace", "SFMono-Regular", "monospace"],
      },
      // radius/* in the foundations: xs 6, sm 10, code 12, md 14, tile 16,
      // lg 18 (cards), xl 22 (glass bars), 2xl 28 (sheets).
      borderRadius: {
        xs: "6px",
        DEFAULT: "10px",
        md: "12px",
        lg: "14px",
        tile: "16px",
        xl: "18px",
        "2xl": "22px",
        "3xl": "28px",
      },
      transitionTimingFunction: {
        out: "cubic-bezier(0.16, 1, 0.3, 1)",
        glide: "cubic-bezier(0.22, 1.12, 0.36, 1)",
      },
      transitionDuration: {
        instant: "90ms",
        quick: "160ms",
        base: "220ms",
        slow: "360ms",
      },
      zIndex: {
        rail: "20",
        panel: "30",
        overlay: "40",
        modal: "50",
        toast: "60",
      },
      keyframes: {
        "fade-in": { from: { opacity: "0" }, to: { opacity: "1" } },
        flash: { "0%": { backgroundColor: "hsl(var(--primary) / 0.18)" }, "100%": { backgroundColor: "transparent" } },
      },
      animation: {
        "fade-in": "fade-in 220ms cubic-bezier(0.16, 1, 0.3, 1)",
        flash: "flash 1.2s ease-out",
      },
    },
  },
  plugins: [],
};

export default config;
