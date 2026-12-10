// =============================================================================
// compat.go — Minimal stand-in for the upstream Wails App type.
// =============================================================================
//
// The engine test compressor_test.go is copied VERBATIM from the desktop repo,
// and one of its tests (TestAnalyzeComposition) calls
//
//	app := &App{}
//	res := app.AnalyzePptx(path)
//
// Upstream, App lives in app.go, which imports Wails and is therefore not
// copied here. This file provides just enough of App for that verbatim test to
// compile and run. The web server itself never uses App: it works through
// *Session (session.go) instead.
// =============================================================================

package main

// App is a Wails-free stand-in for the desktop app's bound struct. It has no
// state: only the methods the verbatim upstream tests call are provided.
type App struct{}

// AnalyzePptx mirrors upstream App.AnalyzePptx(path) AnalysisResult by
// delegating to the shared analyzePackage (analysis.go).
func (a *App) AnalyzePptx(path string) AnalysisResult {
	res, _ := analyzePackage(path)
	return res
}
