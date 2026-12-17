package functions

var rouletteDefinitions = []rouletteDefinition{
	{"create", "roulette_id [\"Name\"]", "Creates an empty roulette with the default wheel design. The ID starts with a lowercase letter and uses letters, numbers, _ or -; the name defaults to the ID. Returns an error when a roulette with that ID already exists. Up to 20 roulettes per channel.", 1, 40, []string{"roulette.create polls \"Poll tie-breaker\""}, []string{"create roulette", "new wheel", "crear ruleta"}, false},
	{"delete", "roulette_id", "Deletes a roulette with all its prizes and settings. This cannot be undone. Refused while a roulette is spinning.", 1, 1, []string{"roulette.delete polls"}, []string{"delete roulette", "remove wheel", "eliminar ruleta", "borrar ruleta"}, true},
	{"clear", "roulette_id", "Removes every prize and keeps the roulette, its design and its settings. Refused while a roulette is spinning.", 1, 1, []string{"roulette.clear polls"}, []string{"empty roulette", "remove all prizes", "vaciar ruleta", "limpiar ruleta"}, true},
	{"fill", "roulette_id list", "Replaces every prize with the given list in one save: one slot of weight 1 per entry. The list is a list value such as $(poll.tied), %(names) or %[a, b], or several quoted labels. Refused while a roulette is spinning.", 2, 500, []string{"roulette.fill polls $(poll.tied)", "roulette.fill polls \"Pizza\" \"Tacos\""}, []string{"replace prizes", "set prizes", "tie breaker", "llenar ruleta", "desempate"}, true},
	{"add", "roulette_id \"item label\" [multiplier] [weight]", "Adds an item; multiplier creates copies, weight sets chance per copy.", 2, 4, []string{"roulette.add giveaways \"VIP for a day\" 3 10"}, []string{}, false},
	{"remove", "roulette_id item_id", "Removes an item and all its copies.", 2, 2, []string{"roulette.remove giveaways item_id"}, []string{}, true},
	{"update", "roulette_id item_id multiplier [weight]", "Updates an item multiplier and optionally its weight.", 3, 4, []string{"roulette.update giveaways item_id 3 10"}, []string{}, false},
	{"shuffle", "roulette_id", "Shuffles individual copies without changing odds.", 1, 1, []string{}, []string{}, false},
	{"switch", "roulette_id", "Selects the active roulette without changing visibility.", 1, 1, []string{}, []string{}, false},
	{"show", "", "Shows the active roulette overlay.", 0, 0, []string{}, []string{}, false},
	{"hide", "", "Hides the roulette overlay without cancelling its draw.", 0, 0, []string{}, []string{}, false},
	{"start", "[roulette_id]", "Starts the active or specified roulette and saves one authoritative winner.", 0, 1, []string{}, []string{}, false},
	{"result", "[roulette_id]", "Returns the most recently completed winner label.", 0, 1, []string{}, []string{}, false},
}
