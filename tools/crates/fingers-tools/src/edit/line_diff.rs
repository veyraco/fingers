//! The shortest way from one list of lines to another.
//!
//! There are often several shortest ways, and the recorded answers show one of them. So this follows the algorithm of
//! jsdiff 8.0.4 (<https://github.com/kpdecker/jsdiff>) step by step, which is a variant of the one by Myers. Its
//! notice:
//!
//! > BSD 3-Clause License
//! >
//! > Copyright (c) 2009-2015, Kevin Decker. All rights reserved.
//! >
//! > Redistribution and use in source and binary forms, with or without modification, are permitted provided that the
//! > following conditions are met:
//! >
//! > 1. Redistributions of source code must retain the above copyright notice, this list of conditions and the
//! >    following disclaimer.
//! >
//! > 2. Redistributions in binary form must reproduce the above copyright notice, this list of conditions and the
//! >    following disclaimer in the documentation and/or other materials provided with the distribution.
//! >
//! > 3. Neither the name of the copyright holder nor the names of its contributors may be used to endorse or promote
//! >    products derived from this software without specific prior written permission.
//! >
//! > THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS" AND ANY EXPRESS OR IMPLIED
//! > WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A
//! > PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY
//! > DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO,
//! > PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER
//! > CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR
//! > OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH
//! > DAMAGE.

use std::rc::Rc;

/// The largest number of removed and added lines for which the shortest way is searched. The time grows with its
/// square, and no signal can stop the search.
const MAX_CHANGES: usize = 4_000;

/// What happened to a line.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Change {
    Kept,
    Removed,
    Added,
}

/// Neighbouring lines to which the same happened.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) struct Run {
    pub(super) change: Change,
    pub(super) lines: usize,
}

/// Returns the runs that turn `old` into `new`, in order. Two neighbours never have the same change.
///
/// Past [`MAX_CHANGES`] the answer is right but not the shortest: everything between the equal lines at the start and
/// the equal lines at the end is removed and added.
pub(super) fn diff_lines(old: &[&str], new: &[&str]) -> Vec<Run> {
    let most_changes = (old.len() + new.len()).min(MAX_CHANGES);
    search(old, new, most_changes).unwrap_or_else(|| replace_middle(old, new))
}

/// The search of Myers. `furthest` holds, for every diagonal, the way that got furthest with the changes so far; the
/// number of a diagonal is the number of removed lines minus the number of added ones.
fn search(old: &[&str], new: &[&str], most_changes: usize) -> Option<Vec<Run>> {
    let mut way = Way { old: 0, last: None };
    if way.follow(old, new, 0) {
        return Some(way.runs());
    }
    let mut furthest: Vec<Option<Way>> = vec![None; 2 * most_changes + 3];
    let middle = most_changes as isize + 1;
    furthest[most_changes + 1] = Some(way);
    // Once a way is at the end of one list, the diagonals beyond it lead nowhere.
    let (mut lowest, mut highest) = (isize::MIN, isize::MAX);
    for changes in 1..=most_changes as isize {
        let mut diagonal = lowest.max(-changes);
        while diagonal <= highest.min(changes) {
            let at = (middle + diagonal) as usize;
            // No other diagonal of this round needs the way below.
            let before_removal = furthest[at - 1].take().filter(|way| way.old < old.len());
            let before_addition = furthest[at + 1].as_ref().filter(|way| {
                let new_line = way.old as isize - diagonal - 1;
                (0..new.len() as isize).contains(&new_line)
            });
            let way = match (before_removal, before_addition) {
                (Some(removal), Some(addition)) if removal.old >= addition.old => {
                    Some(removal.step(Change::Removed))
                }
                (_, Some(addition)) => Some(addition.step(Change::Added)),
                (Some(removal), None) => Some(removal.step(Change::Removed)),
                (None, None) => None,
            };
            let way = match way {
                Some(mut way) => {
                    if way.follow(old, new, diagonal) {
                        return Some(way.runs());
                    }
                    if way.old >= old.len() {
                        highest = highest.min(diagonal - 1);
                    }
                    if way.old as isize - diagonal >= new.len() as isize {
                        lowest = lowest.max(diagonal + 1);
                    }
                    Some(way)
                }
                None => None,
            };
            furthest[at] = way;
            diagonal += 2;
        }
    }
    None
}

/// A way through both lists: how many old lines it has passed, and how. The diagonal gives the new lines.
#[derive(Clone)]
struct Way {
    old: usize,
    last: Option<Rc<Step>>,
}

/// The last run of a way. Ways share the runs before it.
struct Step {
    run: Run,
    previous: Option<Rc<Step>>,
}

impl Way {
    /// This way with one line more removed or added.
    fn step(&self, change: Change) -> Self {
        let (lines, previous) = match &self.last {
            Some(step) if step.run.change == change => (step.run.lines + 1, step.previous.clone()),
            last => (1, last.clone()),
        };
        Self {
            old: self.old + usize::from(change == Change::Removed),
            last: Some(Rc::new(Step {
                run: Run { change, lines },
                previous,
            })),
        }
    }

    /// Passes the equal lines that come next. Reports whether both lists are at their end.
    fn follow(&mut self, old: &[&str], new: &[&str], diagonal: isize) -> bool {
        // A way never has a negative number of new lines.
        let passed = (self.old as isize - diagonal) as usize;
        let (old_left, new_left) = (&old[self.old..], &new[passed..]);
        let lines = old_left
            .iter()
            .zip(new_left)
            .take_while(|(old, new)| old == new)
            .count();
        if lines > 0 {
            self.old += lines;
            let run = Run {
                change: Change::Kept,
                lines,
            };
            self.last = Some(Rc::new(Step {
                run,
                previous: self.last.take(),
            }));
        }
        lines == old_left.len() && lines == new_left.len()
    }

    fn runs(&self) -> Vec<Run> {
        let steps = std::iter::successors(self.last.as_deref(), |step| step.previous.as_deref());
        let mut runs: Vec<_> = steps.map(|step| step.run).collect();
        runs.reverse();
        runs
    }
}

impl Drop for Step {
    /// Frees the runs before this one in a loop. The default would call itself once for each and could use up the
    /// stack.
    fn drop(&mut self) {
        let mut next = self.previous.take();
        while let Some(mut step) = next.and_then(Rc::into_inner) {
            next = step.previous.take();
        }
    }
}

fn replace_middle(old: &[&str], new: &[&str]) -> Vec<Run> {
    let start = old.iter().zip(new).take_while(|(old, new)| old == new).count();
    let (old, new) = (&old[start..], &new[start..]);
    let end = old
        .iter()
        .rev()
        .zip(new.iter().rev())
        .take_while(|(old, new)| old == new)
        .count();
    let runs = [
        (Change::Kept, start),
        (Change::Removed, old.len() - end),
        (Change::Added, new.len() - end),
        (Change::Kept, end),
    ];
    runs.into_iter()
        .filter(|(_, lines)| *lines > 0)
        .map(|(change, lines)| Run { change, lines })
        .collect()
}

#[cfg(test)]
mod tests {
    use proptest::collection::vec;
    use proptest::prelude::*;

    use super::*;

    /// Follows the runs, checks that kept lines are equal, and returns the new lines they give.
    fn replay<'a>(old: &[&'a str], new: &[&'a str], runs: &[Run]) -> Vec<&'a str> {
        let (mut old, mut added, mut result) = (old.iter(), new.iter(), Vec::new());
        for run in runs {
            for _ in 0..run.lines {
                match run.change {
                    Change::Kept => {
                        added.next();
                        result.push(*old.next().unwrap());
                    }
                    Change::Removed => {
                        old.next().unwrap();
                    }
                    Change::Added => result.push(*added.next().unwrap()),
                }
            }
        }
        assert_eq!(old.next(), None);
        result
    }

    fn changed(runs: &[Run]) -> usize {
        runs.iter()
            .filter(|run| run.change != Change::Kept)
            .map(|run| run.lines)
            .sum()
    }

    proptest! {
        #[test]
        fn the_runs_turn_the_old_lines_into_the_new_ones(
            old in vec(prop_oneof![Just("a"), Just("b"), Just("c")], 0..12),
            new in vec(prop_oneof![Just("a"), Just("b"), Just("c")], 0..12),
        ) {
            let shortest = diff_lines(&old, &new);
            prop_assert_eq!(replay(&old, &new, &shortest), new.clone());
            prop_assert!(shortest.windows(2).all(|pair| pair[0].change != pair[1].change));
            let simple = replace_middle(&old, &new);
            prop_assert_eq!(replay(&old, &new, &simple), new);
            prop_assert!(changed(&shortest) <= changed(&simple));
        }
    }

    #[test]
    fn a_very_large_change_is_shown_as_one() {
        let lines = |name: &str| (0..50_000).map(|n| format!("{name} {n}\n")).collect::<Vec<_>>();
        let (old, new) = (lines("old"), lines("new"));
        let old: Vec<_> = std::iter::once("same\n")
            .chain(old.iter().map(String::as_str))
            .collect();
        let new: Vec<_> = std::iter::once("same\n")
            .chain(new.iter().map(String::as_str))
            .collect();
        let run = |change, lines| Run { change, lines };
        let expected = [
            run(Change::Kept, 1),
            run(Change::Removed, 50_000),
            run(Change::Added, 50_000),
        ];
        assert_eq!(replace_middle(&old, &new), expected);
        // The search gives up before it takes long. With few changes allowed that is quick even without optimizing.
        assert_eq!(search(&old, &new, 100), None);
    }
}
