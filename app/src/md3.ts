// Material Design 3, set up the way the library's own guide does it.
//
// A page of web components takes one base, not the all-in-one sheet:
// `material/styles/base-elements` carries the theme, the tokens, the reset and
// the contrast modes, and unlike `material/styles` it sits in ordered cascade
// layers, so the app's own unlayered CSS wins over it whatever its specificity.
// The type scale is a second sheet, which the base's import order puts after it.
//
// Each component then takes its own stylesheet and its own register call: the
// element adopts that stylesheet into its shadow root, and a `define*` whose CSS
// was not imported warns and names the missing import.

import "material/styles/base-elements";
import "material/styles/typography";

import "material/elements/css/button";
import "material/elements/css/checkbox";
import "material/elements/css/icon-button";
import "material/elements/css/snackbar";
import "material/elements/css/text-field";
import "material/elements/css/top-app-bar";

import {
  defineButton,
  defineCheckbox,
  defineIconButton,
  defineSnackbar,
  defineTextField,
  defineTopAppBar,
} from "material/elements";

defineTextField();
defineButton();
defineCheckbox();
defineIconButton();
defineSnackbar();
defineTopAppBar();

// Icons are markup, not names: an element's `icon` is read as HTML at creation.
// `icons.ts` owns the paths and hands each element its markup after it renders.
export { fillIcons } from "./icons";
