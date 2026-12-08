package model

// StatusMaxCharacters is the most characters a status may hold: the limit the Mastodon API advertises
// to clients, and the one the web conversation view enforces on a direct message.  A content warning
// counts toward it, as it does on Mastodon.
const StatusMaxCharacters = 500
