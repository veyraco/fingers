package session

// The texts around what a session entry tells the model. They are the bytes of the files under
// conformance/texts, cut at their placeholders; TestTexts compares them. The model has read them
// in stored conversations, so they must not change.
const (
	summaryPrefix       = "The conversation history before this point was compacted into the following summary:\n\n<summary>\n"
	summarySuffix       = "\n</summary>"
	branchSummaryPrefix = "The following is a summary of a branch that this conversation came back from:\n\n<summary>\n"
	branchSummarySuffix = "</summary>"

	bashRanBefore       = "Ran `"
	bashRanAfter        = "`\n"
	bashOutputBefore    = "```\n"
	bashOutputAfter     = "\n```"
	bashNoOutput        = "(no output)"
	bashCancelled       = "\n\n(command cancelled)"
	bashExitCodeBefore  = "\n\nCommand exited with code "
	bashTruncatedBefore = "\n\n[Output truncated. Full output: "
	bashTruncatedAfter  = "]"
)
