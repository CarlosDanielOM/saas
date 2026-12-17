package memory

import (
	"regexp"
	"strings"
)

var wordPattern = regexp.MustCompile(`[A-Za-z]+`)

var languagePatterns = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{
		name:    "english",
		pattern: regexp.MustCompile(`(?i)\b(the|be|to|of|and|a|in|that|have|i|it|for|not|on|with|he|as|you|do|at|this|but|his|by|from|they|we|say|her|she|or|an|will|my|one|all|would|there|their|what|so|up|out|if|about|who|get|which|go|me|when|make|can|like|time|no|just|him|know|take|people|into|year|your|good|some|could|them|see|other|than|then|now|look|only|come|its|over|think|also|back|after|use|two|how|our|work|first|well|way|even|new|want|because|any|these|give|day|most|us)\b`),
	},
	{
		name:    "spanish",
		pattern: regexp.MustCompile(`(?i)\b(el|la|de|que|y|a|en|un|ser|se|no|haber|por|con|su|para|como|estar|tener|le|lo|to` + `do|pero|más|hacer|o|poder|decir|este|ir|otro|ese|sí|si|ya|ver|porque|saber|dar|cuando|muy|hasta|donde|quien|desde|sin|sobre|entre|así|nos|también|me|hay|aunque|tal|vez|bien|tanto|ahora|siempre|entonces|aqui|nada|alguien|alguno|algo|aquel|esa|esta|estos|estoy|está|están|fuera|mi|mí|mía|mío|mucho|muchos|ni|nosotros|nuestra|nuestras|nuestro|nuestros|os|otra|otras|otros|poco|primera|primero|puede|pueden|pues|qué|quién|quiénes|sé|sea|seas|sean|seáis|segun|según|sido|siendo|sino|sois|somos|son|soy|sus|suya|suyas|suyo|suyos|tan|tanta|tantas|tantos|te|tendrá|tendrán|tengo|ti|tiene|tienen|toda|todas|todavía|todos|tu|tú|tus|tuya|tuyas|tuyo|tuyos|última|último|una|unas|uno|unos|usted|ustedes|va|van|veces|yo|él)\b`),
	},
	{
		name:    "portuguese",
		pattern: regexp.MustCompile(`(?i)\b(o|a|os|as|de|do|da|dos|das|em|para|por|com|sem|um|uma|uns|umas|ser|estar|ter|haver|fazer|ir|poder|dever|querer|saber|ou|e|mas|também|já|ainda|se|não|sim|então|assim|porque|pois|que|quem|onde|quando|como|quanto|qual|quais|qualquer|algum|alguma|alguns|algumas|nenhum|nenhuma|to` + `do|toda|todos|todas|muito|muita|muitos|muitas|pouco|pouca|poucos|poucas|esse|essa|esses|essas|isto|isso|aquilo|meu|minha|meus|minhas|teu|tua|teus|tuas|seu|sua|seus|suas|nosso|nossa|nossos|nossas|esta|me|te|nos|lhe|lhes|mim|ti|ele|ela|nós|vós|eles|elas|outro|outra|outros|outras|mesmo|mesma|mesmos|mesmas|tanto|tanta|tantos|tantas|cada|certo|certa|certos|certas|diversos|diversas|vários|várias|bom|boa|bons|boas|grande|grandes|pequeno|pequena|pequenos|pequenas|novo|nova|novos|novas|velho|velha|velhos|velhas|vir|dar|dizer|ver|pôr|ficar|sair|entrar|chegar|partir|passar|deixar|levar|trazer|tomar|pegar|arrancar|tirar|colocar|meter|introduzir|inserir|juntar|adicionar|acrescentar|somar|unir|ligar|conectar|desconectar|desligar|abrir|fechar)\b`),
	},
	{
		name:    "french",
		pattern: regexp.MustCompile(`(?i)\b(le|la|les|de|du|des|un|une|et|ou|où|que|qui|quoi|dont|lequel|laquelle|lesquels|lesquelles|ce|cet|cette|ces|mon|ma|mes|ton|ta|tes|son|sa|ses|notre|nos|votre|vos|leur|leurs|tout|toute|tous|toutes|même|autres|autre|certains|certaine|certaines|plusieurs|chaque|aucun|aucune|aucuns|aucunes|nul|nulle|nuls|nulles|quelques|peu|beaucoup|trop|pas|non|ne|ni|car|mais|donc|or|en|vers|chez|avec|sans|sur|sous|dans|par|pour|contre|entre|pendant|depuis|jusqu|avant|après|au|aux|à|y|dedans|dehors|haut|bas|ici|là|loin|près|bientôt|maintenant|alors|ensuite|puis|finalement|souvent|toujours|jamais|parfois|rarement|ainsi|comment|combien|pourquoi|quand|je|tu|il|elle|nous|vous|ils|elles|on|ceci|cela|ça|rien|quelque|chose|personne|chacun|plus|moins|autant|mieux|pire|bien|mal|bon|mauvais|vrai|faux|grand|petit|beau|laid|nouveau|vieux|jeune|long|court|gros|mince|fort|faible|riche|pauvre|heureux|malheureux|facile|difficile|possible|impossible|certain|probable|être|avoir|faire|aller|dire|voir|pouvoir|vouloir|savoir|devoir|venir|mettre|prendre|donner|parler|trouver|penser|croire|passer|aimer|regarder|entendre|écouter|comprendre|connaître|sembler|devenir|rester|sortir|entrer|arriver|partir|retourner|rentrer|revenir|monter|descendre|tomber)\b`),
	},
}

// DetectLanguage mirrors detectLanguage in openrouter/embeddings.ai.ts: word
// frequency across ASCII word tokens, with the threshold and tie behavior of
// the baseline. Only 'en' and 'es' are treated as supported by the summary
// context builder; other detected languages fall back to 'es' there.
func DetectLanguage(text string, threshold float64) string {
	words := wordPattern.FindAllString(strings.ToLower(text), -1)
	if len(words) == 0 {
		return "unknown"
	}
	bestLanguage := "unknown"
	bestScore := 0.0
	for _, entry := range languagePatterns {
		matches := 0
		for _, word := range words {
			if entry.pattern.MatchString(word) {
				matches++
			}
		}
		percentage := float64(matches) / float64(len(words))
		if percentage > bestScore && percentage >= threshold {
			bestScore = percentage
			bestLanguage = entry.name
		}
	}
	return bestLanguage
}
