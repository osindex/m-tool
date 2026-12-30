package uiapp

import "github.com/egoist/mygo/ui"

// Crisp 16x16 optical geometric SVG icon family following github.com/Jaksenc/icon-design:
// - Uniform 16x16 viewBox, 1.35px stroke (quiet geometric weight at 14-16px UI size)
// - Pure currentColor paint, transparent interiors, round caps & joins, light/dark safe.
var (
	// Proxy / Network Globe
	icNavProxy = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><circle cx="8" cy="8" r="5.75"/><path d="M2.5 8h11M8 2.25c1.75 1.55 2.65 3.45 2.65 5.75S9.75 12.2 8 13.75C6.25 12.2 5.35 10.3 5.35 8S6.25 3.8 8 2.25Z"/></svg>`))

	// Terminal
	icNavTerminal = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="2.75" width="12" height="10.5" rx="2"/><path d="m4.75 6.25 2.25 1.75-2.25 1.75M8.5 9.75h2.75"/></svg>`))

	// AI Chat
	icNavChat = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><path d="M3 3.25h10a1.25 1.25 0 0 1 1.25 1.25v6.25A1.25 1.25 0 0 1 13 12H6.5L3.25 14v-2H3a1.25 1.25 0 0 1-1.25-1.25V4.5A1.25 1.25 0 0 1 3 3.25Z"/></svg>`))

	// Remote Agent Debug & OpsDock MCP Workbench (server node + diagnostic pulse)
	icNavOpsDebug = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><rect x="2.25" y="2.5" width="11.5" height="4.5" rx="1.25"/><rect x="2.25" y="9" width="11.5" height="4.5" rx="1.25"/><path d="M5 4.75h.01M5 11.25h.01M8 4.75h3.25M8 11.25h3.25"/></svg>`))

	// Unified Memory Library (stacked geometric layers / memory vault)
	icNavMemory = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><path d="M8 2.25 13.75 5.25 8 8.25 2.25 5.25 8 2.25Z"/><path d="M2.25 8.25 8 11.25 13.75 8.25"/><path d="M2.25 11.25 8 14.25 13.75 11.25"/></svg>`))

	// LAN Transfer & Chat (two synced nodes / transfer arrows)
	icNavLan = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><path d="M3 5.25h10M10.75 3 13 5.25 10.75 7.5M13 10.75H3M5.25 8.5 3 10.75 5.25 13"/></svg>`))

	// DevTools & Mirrors (package / cube)
	icNavDevTools = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><path d="M8 2 13.25 5v6L8 14l-5.25-3V5L8 2Z"/><path d="M8 8v6M8 8l5.25-3M8 8 2.75 5"/></svg>`))

	// Image Studio
	icNavStudio = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><rect x="2.25" y="2.5" width="11.5" height="11" rx="2"/><circle cx="5.75" cy="6" r="1"/><path d="m13.5 10.75-3-3-3.25 3.25-1.5-1.5-3.25 3"/></svg>`))

	// Code Editor
	icNavCode = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><path d="m5.5 4.75-3 3.25 3 3.25M10.5 4.75l3 3.25-3 3.25M9 3.25l-2 9.5"/></svg>`))

	// Plugin Market (4-module geometric grid with active corner block)
	icNavMarket = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><rect x="2.25" y="2.25" width="4.75" height="4.75" rx="1.1"/><rect x="2.25" y="9" width="4.75" height="4.75" rx="1.1"/><rect x="9" y="9" width="4.75" height="4.75" rx="1.1"/><path d="M11.375 2.5v4.25M9.25 4.625h4.25"/></svg>`))

	// Dynamic Plugin Workspace entry (geometric diamond module)
	icNavPlugin = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><path d="M8 2.25 13.5 8 8 13.75 2.5 8 8 2.25Z"/><circle cx="8" cy="8" r="1.5"/></svg>`))

	// Settings
	icNavSettings = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><circle cx="8" cy="8" r="2.25"/><path d="M8 2v1.5M8 12.5V14M2 8h1.5M12.5 8H14M3.75 3.75l1.05 1.05M11.2 11.2l1.05 1.05M12.25 3.75 11.2 4.8M4.8 11.2l-1.05 1.05"/></svg>`))

	// Workspace Folder
	icFolder = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><path d="M2.25 4.25a1.25 1.25 0 0 1 1.25-1.25h2.75l1.5 1.5h4.75a1.25 1.25 0 0 1 1.25 1.25v6a1.25 1.25 0 0 1-1.25 1.25h-9a1.25 1.25 0 0 1-1.25-1.25v-7.5Z"/></svg>`))
)

func navIconFor(id string) *ui.SVG {
	switch id {
	case NavProxy:
		return icNavProxy
	case NavTerminal:
		return icNavTerminal
	case NavChat:
		return icNavChat
	case NavOpsDebug:
		return icNavOpsDebug
	case NavMemory:
		return icNavMemory
	case NavLanShare:
		return icNavLan
	case NavDevTools:
		return icNavDevTools
	case NavStudio:
		return icNavStudio
	case NavCode:
		return icNavCode
	case NavMarket:
		return icNavMarket
	case NavSettings:
		return icNavSettings
	default:
		return nil
	}
}
