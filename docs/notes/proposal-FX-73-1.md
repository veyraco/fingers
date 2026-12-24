# Proposal FX-73-1: the row of an order says that the run that placed it has ended

**Status: applied** by [FX-73](../built/FX-73.md), which was asked to choose between the two ways below. One field is added; nothing
that is stored or sent changes its form.

## The question

The end of a run cancels the open sub-jobs that the run placed (FG49, FG58). FG58 also hands a later attempt the earlier result
for the same tool, target and arguments. For a call that placed a sub-job that would be a sub-job without a result, and the model could
never place it again. So the engine has to know that a sub-job was cancelled by this rule. A sub-job that a person cancelled, or that
ended by itself, is handed back as before.

## The two ways

| Way | For | Against |
| --- | --- | --- |
| A mark on the change row of the call that placed the sub-job | The engine reads these rows anyway | The row does not say which sub-job it placed when the change stayed inside the platform. The step would write to a row of a run that has ended. A second mark would still be needed for the order |
| **A mark on the row of the order, and a read of the order** | One fact in one place. The order needs it itself: a sub-job that still runs is closed as cancelled only when its run ends, and must not go back into the queue then | One read of an order for each earlier result that names one |

The second way is built.

## What is added or asked for

| Contract | What |
| --- | --- |
| `runstate/api.go` | `OrderRow.PlacerEnded`: the run that placed this sub-job ended while the sub-job was open |
| `runstate/rules.go` | `TakenAlong`, `HoldsPlaceBack` with `ErrOpenBelow` and `OpenBelowRetry`, `CloseWith`, `CancelledWithPlacer`, as pure functions |
| `runstate/rules.go` | `CheckMove` and `ErrPlacerEnded`: a sub-job is neither taken in nor opened again after the run that placed it has ended |
| The owner of a tool that places a sub-job | Its answer to `CloseKey` names the sub-job in `ToolResult.WaitFor`, as its answer to the call did. Without the name the earlier result is handed back |

## Who is affected

- **A platform's own store** keeps one more column and makes more steps: "Rollout" on the page of FX-73.
- **Orders from before** have no mark. Nothing changes for them.
