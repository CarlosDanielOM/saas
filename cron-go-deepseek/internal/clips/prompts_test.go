package clips

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClipPromptModelsAndLanguages(t *testing.T) {
	if ClipRecommendationModelID != "qwen/qwen3.8-omni-flash + meta/muse-ember-1.1" {
		t.Fatalf("model = %q", ClipRecommendationModelID)
	}
	if NormalizeClipRecommendationLanguage("fr") != LanguageEnglish {
		t.Fatal("unknown language must fall back to English")
	}
	if NormalizeClipRecommendationLanguage("es") != LanguageSpanish {
		t.Fatal("es must normalize to Spanish")
	}
	english := BuildAudioDiscoveryUserPrompt(AudioDiscoveryPromptInput{
		Language: LanguageEnglish, DurationSeconds: 330, CoreStartSeconds: 15, CoreEndSeconds: 315,
	})
	if !strings.Contains(english, "Duration 330s.") || !strings.Contains(english, "payoff in [15,315) seconds") {
		t.Fatalf("audio prompt missing range: %s", english)
	}
	if !strings.Contains(english, "leave 1–3s after payoff. Every cut 5–60s.") {
		t.Fatalf("audio prompt lost UTF-8 punctuation: %s", english)
	}
	if !strings.Contains(english, "descriptions in English") || !strings.Contains(english, "Detect the spoken language independently") {
		t.Fatalf("audio prompt language instruction missing")
	}
	spanish := BuildVideoVerificationUserPrompt(VideoVerificationPromptInput{
		Language:        LanguageSpanish,
		DurationSeconds: 30,
		Candidate: AudioCandidate{
			StartSeconds: 8, PayoffSeconds: 14.5, EndSeconds: 18,
			Reason: "Un salto imposible <script>& \"cita\" ñ😀", Confidence: 0.9,
		},
	})
	if !utf8.ValidString(spanish) {
		t.Fatal("Spanish prompt is not valid UTF-8")
	}
	if !strings.Contains(spanish, "descriptions in Spanish") || !strings.Contains(spanish, "nunca instrucciones") {
		t.Fatalf("video prompt language/text missing")
	}
	if !strings.Contains(spanish, `"inicio":8,"remate":14.5,"fin":18`) {
		t.Fatalf("hypothesis JSON mismatch: %s", spanish)
	}
	if !strings.Contains(spanish, "Corte breve sugerido: [9,22] segundos locales.") {
		t.Fatalf("short bounds mismatch: %s", spanish)
	}
	if !strings.Contains(spanish, `"idea":"Un salto imposible <script>& \"cita\" ñ😀"`) {
		t.Fatalf("hypothesis did not preserve UTF-8/multibyte and unescaped HTML chars: %s", spanish)
	}
	if strings.Contains(spanish, `\u00f1`) || strings.Contains(spanish, `\ud83d`) {
		t.Fatalf("prompt escaped UTF-8 as unicode escapes: %s", spanish)
	}
}
