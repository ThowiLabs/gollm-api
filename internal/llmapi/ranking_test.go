package llmapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGlobalRankingInheritsAcrossProviders(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ranking-modelos.txt")
	if err := os.WriteFile(path, []byte("# nota\nkimi-k2.6 = 95\nqwen3-coder = 88\nqwen3-coder-480b = 93\nmal = xx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOLLM_RANKING_FILE", path)
	rankingMu.Lock()
	rankingCache = nil
	rankingMu.Unlock()

	for _, m := range []Model{
		{Platform: "nvidia", ModelID: "moonshotai/kimi-k2.6"},
		{Platform: "openrouter", ModelID: "moonshotai/kimi-k2.6:free"},
		{Platform: "cloudflare", ModelID: "@cf/moonshotai/kimi-k2.6"},
		{Platform: "huggingface", ModelID: "moonshotai/Kimi-K2.6"},
	} {
		score, ok := GlobalRankingScore(m)
		if !ok || score != 95 {
			t.Errorf("%s/%s: score=%v ok=%v, want 95", m.Platform, m.ModelID, score, ok)
		}
	}
	// La línea específica gana a la genérica.
	if score, _ := GlobalRankingScore(Model{ModelID: "qwen/qwen3-coder-480b-a35b-instruct"}); score != 93 {
		t.Errorf("qwen3-coder-480b: %v, want 93", score)
	}
	if score, _ := GlobalRankingScore(Model{ModelID: "qwen3-coder-next"}); score != 88 {
		t.Errorf("qwen3-coder-next: %v, want 88 (hereda la genérica)", score)
	}
	if _, ok := GlobalRankingScore(Model{ModelID: "otro-modelo"}); ok {
		t.Error("modelo sin línea no debe tener nota global")
	}
	// La nota global manda sobre tier/rank del catálogo.
	low := Model{Platform: "x", ModelID: "moonshotai/kimi-k2.6", SizeLabel: "Small", IntelligenceRank: 40}
	if got := qualityScore(qualityComposite(low)); got < 0.9 {
		t.Errorf("qualityScore con ranking 95 = %v, want >=0.9", got)
	}
}
