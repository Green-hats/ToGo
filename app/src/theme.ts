// Material Design 3 color roles from one seed, light and dark.
//
// Colors come from @material/material-color-utilities (Material You's HCT
// algorithm), tonal-spot, spec 2025. The controls are hand-built: the window
// is a small desktop shell, and stock web components fight its layout.
// The theme follows the system. There is no appearance setting.

import {
  Hct,
  MaterialDynamicColors,
  SchemeTonalSpot,
  argbFromHex,
  hexFromArgb,
  type DynamicColor,
  type DynamicScheme,
} from "@material/material-color-utilities";

/** Seed is a deep green: go, and the mark on a finished task. */
export const SEED = "#14685A";

type Role = (scheme: DynamicScheme) => DynamicColor;

function roles(colors: MaterialDynamicColors): Array<[string, Role]> {
  return [
    ["background", () => colors.background()],
    ["on-background", () => colors.onBackground()],
    ["surface", () => colors.surface()],
    ["surface-dim", () => colors.surfaceDim()],
    ["surface-bright", () => colors.surfaceBright()],
    ["surface-container-lowest", () => colors.surfaceContainerLowest()],
    ["surface-container-low", () => colors.surfaceContainerLow()],
    ["surface-container", () => colors.surfaceContainer()],
    ["surface-container-high", () => colors.surfaceContainerHigh()],
    ["surface-container-highest", () => colors.surfaceContainerHighest()],
    ["on-surface", () => colors.onSurface()],
    ["surface-variant", () => colors.surfaceVariant()],
    ["on-surface-variant", () => colors.onSurfaceVariant()],
    ["outline", () => colors.outline()],
    ["outline-variant", () => colors.outlineVariant()],
    ["inverse-surface", () => colors.inverseSurface()],
    ["inverse-on-surface", () => colors.inverseOnSurface()],
    ["shadow", () => colors.shadow()],
    ["scrim", () => colors.scrim()],
    ["surface-tint", () => colors.surfaceTint()],
    ["primary", () => colors.primary()],
    ["on-primary", () => colors.onPrimary()],
    ["primary-container", () => colors.primaryContainer()],
    ["on-primary-container", () => colors.onPrimaryContainer()],
    ["inverse-primary", () => colors.inversePrimary()],
    ["secondary", () => colors.secondary()],
    ["on-secondary", () => colors.onSecondary()],
    ["secondary-container", () => colors.secondaryContainer()],
    ["on-secondary-container", () => colors.onSecondaryContainer()],
    ["tertiary", () => colors.tertiary()],
    ["on-tertiary", () => colors.onTertiary()],
    ["tertiary-container", () => colors.tertiaryContainer()],
    ["on-tertiary-container", () => colors.onTertiaryContainer()],
    ["error", () => colors.error()],
    ["on-error", () => colors.onError()],
    ["error-container", () => colors.errorContainer()],
    ["on-error-container", () => colors.onErrorContainer()],
  ];
}

function paint(dark: boolean) {
  const scheme = new SchemeTonalSpot(Hct.fromInt(argbFromHex(SEED)), dark, 0, "2025", "phone");
  const colors = new MaterialDynamicColors();
  const root = document.documentElement;
  for (const [name, role] of roles(colors)) {
    root.style.setProperty(`--md-sys-color-${name}`, hexFromArgb(role(scheme).getArgb(scheme)));
  }
  // Generated inverse-on-surface is about 2.6:1 on inverse-surface. Snackbar
  // text uses a pair that clears 4.5:1.
  root.style.setProperty("--md-sys-color-inverse-on-surface", dark ? "#1a2421" : "#e8f3ef");
  root.dataset.theme = dark ? "dark" : "light";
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
