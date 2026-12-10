package uiapp

import "github.com/egoist/mygo/ui"

// Crisp geometric "M" monogram mark for MCore (renders with currentColor for light/dark theme harmony).
const mcoreMarkSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32" fill="none"><rect x="2" y="2" width="28" height="28" rx="8" stroke="currentColor" stroke-width="2.2"/><path d="M9.5 22.5V9.5L16 17L22.5 9.5V22.5" stroke="currentColor" stroke-width="2.8" stroke-linecap="round" stroke-linejoin="round"/></svg>`

var mcoreLogo = ui.MustParseSVG([]byte(mcoreMarkSVG))
