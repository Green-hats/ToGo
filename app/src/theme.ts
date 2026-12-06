// Material Design 3 colour roles from one seed, for light and dark.
//
// The role names, the state-layer opacities and the shape and type tokens all
// come from `material` (md3.io), the same package the stylesheet is built on:
// `applyScheme` writes the `--mtrl-sys-color-*` custom properties inline on the
// root, which is exactly what a shipped theme file would declare, so the CSS in
// style.css never has to know where a colour came from.
//
// The theme follows the system. There is no appearance setting.

import { applyScheme, createScheme, tonalSpot } from "material/theme/2025";

/** Seed is a deep green: go, and the mark on a finished task. */
export const SEED = "#14685A";

function paint(dark: boolean) {
  const root = document.documentElement;
  const scheme = createScheme(SEED, {
    variant: tonalSpot,
    mode: dark ? "dark" : "light",
    contrast: 0,
    spec: "2025",
  });
  applyScheme(scheme, root);
  // Snackbar text sits on inverse-surface; the generated pair is about 2.6:1.
  // A pair that clears 4.5:1 is worth overriding by hand.
  root.style.setProperty("--mtrl-sys-color-inverse-on-surface", dark ? "#0d1a17" : "#e8f3ef");
  root.dataset.themeMode = dark ? "dark" : "light";
  root.style.colorScheme = dark ? "dark" : "light";
}

export function systemIsDark(): boolean {
  return window.matchMedia("(prefers-color-scheme: dark)").matches;
}

export function applySystemTheme() {
  paint(systemIsDark());
}

/** forceTheme is for screenshots. It does not store a preference. */
export function forceTheme(mode: "light" | "dark") {
  paint(mode === "dark");
}

export function watchSystemTheme() {
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
    applySystemTheme();
  });
}

applySystemTheme();
