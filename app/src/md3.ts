// Material Design 3 for the whole page: the stylesheet, the web components,
// and the icons the components draw.
//
// `material/styles` carries the tokens, the reset, the type scale and the
// styles of components used in the light DOM. `material/elements/css` registers
// each component's own stylesheet, which the element adopts into its shadow
// root: without it the components render as bare HTML, which is why they look
// unstyled if you only register them.
//
// The components are the library's, not the app's: their ripples, state
// layers and motion are the defaults md3.io ships.

import "material/styles";
import "material/elements/css";
import { setIcons } from "material";

import {
  defineButton,
  defineCheckbox,
  defineIconButton,
  defineSnackbar,
  defineTextField,
} from "material/elements";

import { ICON_PATHS } from "./icons";

defineTextField();
defineButton();
defineCheckbox();
defineSnackbar();
defineIconButton();

/** Icons are given as full SVG markup, which the components render as is. */
const icons: Record<string, string> = {};
for (const [name, path] of Object.entries(ICON_PATHS)) {
  icons[name] = `<svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="${path}"/></svg>`;
}
setIcons(icons);
