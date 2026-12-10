package pairing

// wordlist has exactly 256 short, common, distinct words, so each word in a
// pairing code carries 8 bits. Don't edit it: a word one version accepts and
// another rejects breaks pairing between them.
var wordlist = [256]string{
	"acorn", "alarm", "amber", "anchor", "apple", "arrow", "atlas", "autumn",
	"badge", "bagel", "bakery", "bamboo", "banjo", "barn", "basil", "beach",
	"beacon", "bear", "beetle", "bell", "bench", "berry", "bison", "blade",
	"blanket", "bloom", "boat", "bone", "book", "boot", "bottle", "branch",
	"bread", "brick", "bridge", "broom", "bubble", "bucket", "cabin", "cactus",
	"camel", "camera", "candle", "canoe", "canyon", "carpet", "carrot", "castle",
	"cedar", "cello", "chalk", "cherry", "chess", "circle", "citrus", "clock",
	"cloud", "clover", "coast", "cobalt", "cocoa", "comet", "compass", "copper",
	"coral", "cotton", "crane", "crater", "cricket", "crown", "crystal", "cup",
	"daisy", "delta", "desert", "diamond", "dolphin", "dragon", "drum", "dune",
	"eagle", "echo", "ember", "engine", "falcon", "feather", "fern", "ferry",
	"fiddle", "field", "fig", "flame", "flute", "forest", "fossil", "fox",
	"frost", "garden", "garlic", "gecko", "ginger", "glacier", "globe", "goose",
	"granite", "grape", "gravel", "guitar", "hammer", "harbor", "harp", "hazel",
	"helmet", "heron", "hill", "hippo", "honey", "horizon", "iris", "island",
	"ivory", "jacket", "jaguar", "jasmine", "jelly", "jungle", "kayak", "kernel",
	"kettle", "kite", "koala", "ladder", "lagoon", "lantern", "lava", "lemon",
	"lily", "lion", "lizard", "lobster", "locket", "lotus", "lynx", "magnet",
	"mango", "maple", "marble", "meadow", "melon", "meteor", "mint", "mirror",
	"monkey", "moon", "moss", "mountain", "mural", "mushroom", "needle", "nest",
	"noodle", "nutmeg", "oak", "oasis", "ocean", "olive", "onion", "orbit",
	"orchid", "otter", "owl", "paddle", "palm", "panda", "paper", "parrot",
	"peach", "pebble", "pencil", "pepper", "piano", "pigeon", "pillow", "pine",
	"planet", "plum", "pocket", "pond", "poppy", "pretzel", "prism", "puzzle",
	"quartz", "quill", "rabbit", "radio", "rain", "raven", "reef", "ribbon",
	"river", "robin", "rocket", "rose", "ruby", "saddle", "sage", "salmon",
	"sand", "satin", "scarf", "shell", "shield", "silver", "sketch", "sled",
	"snow", "sparrow", "spider", "spoon", "spruce", "squid", "star", "stone",
	"storm", "sugar", "summit", "sun", "swan", "table", "tiger", "timber",
	"tomato", "topaz", "torch", "tower", "tulip", "tundra", "turtle", "umbrella",
	"valley", "velvet", "violin", "volcano", "wagon", "walnut", "walrus", "whale",
	"willow", "window", "winter", "wizard", "wolf", "yarn", "yogurt", "zebra",
}
