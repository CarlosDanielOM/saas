package commandai

// astParserToolUserID mirrors ast_parser.tool.ts: the self-moderation target
// is forwarded only when the tool context's user ID is an exact, nonempty
// match for the verified EventSub chatter_user_id tag. Missing, mismatched or
// forged IDs degrade to an empty user ID without touching authorization.
func astParserToolUserID(tc ToolContext) string {
	if tc.UserID == "" || tc.Tags.ChatterUserID == "" {
		return ""
	}
	if tc.UserID != tc.Tags.ChatterUserID {
		return ""
	}
	return tc.UserID
}
