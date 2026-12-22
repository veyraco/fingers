//! `grep`: the lines that match a regular expression.

use std::fs::File;
use std::io::{self, Read};
use std::path::Path;

use grep_regex::{RegexMatcher, RegexMatcherBuilder};
use grep_searcher::{BinaryDetection, Searcher, SearcherBuilder, Sink, SinkContext, SinkMatch};
use ignore::overrides::{Override, OverrideBuilder};
use rustix::fs::OFlags;

use super::disk::{Folder, open};
use super::stop::{Failure, Stop};
use super::walk::{WalkOptions, below, unreadable, walk};
use super::{Site, listing};
use crate::args::GrepArgs;
use crate::policy::AllowedPath;
use crate::protocol::{MAX_SHOWN_BYTES, ToolOutput};
use crate::search_format::{DEFAULT_MATCHES, FoundLine, MatchFormat, MatchList, ResultLimit, context_lines};
use crate::text::{fill, frozen};

/// The largest line, or group of lines around a match, that a search holds in memory. A file with a larger one is
/// reported as unreadable.
const MAX_HELD_BYTES: usize = 64 * 1024 * 1024;

/// How many files that could not be read an answer names.
const MAX_PROBLEMS: usize = 20;

pub(super) fn run(args: &GrepArgs<'_>, site: &Site<'_>) -> Result<ToolOutput, Failure> {
    let start = site.start(args.path)?;
    let Ok(found) = start.real.metadata() else {
        let named = start.named.display();
        return Err(Failure::Told(fill(
            frozen!("grep/error_path.txt"),
            &[("path", &named)],
        )));
    };
    // The recorded answers begin with the name of the program that the old tool called.
    let matcher = matcher(args).map_err(|error| Failure::Told(format!("rg: {error}")))?;
    let limits = &site.request.limits;
    let format = MatchFormat {
        form: site.request.search_form,
        context: context_lines(args.context),
        limit: ResultLimit::new(args.limit, DEFAULT_MATCHES),
        max_bytes: limits.max_bytes.get() as usize,
    };
    // More lines than an answer has bytes are never shown.
    let context = format.context.min(MAX_SHOWN_BYTES.into()) as usize;
    let mut searcher = SearcherBuilder::new();
    searcher
        .line_number(true)
        .before_context(context)
        .after_context(context)
        .heap_limit(Some(MAX_HELD_BYTES));
    let mut search = Search {
        stop: &site.stop,
        matcher,
        list: MatchList::new(format),
        is_complete: false,
        problems: Vec::new(),
    };
    if found.is_dir() {
        // A file with a zero byte is no text. Only a file that the call names is searched in spite of it.
        searcher.binary_detection(BinaryDetection::quit(0));
        search.folder(site, &start, overrides(args.glob, &start.real)?, searcher.build())?;
    } else {
        let name = start.named.file_name().unwrap_or_default().to_string_lossy();
        let file = open(&start.real, OFlags::RDONLY);
        search.file(&mut searcher.build(), file, &name)?;
    }
    search.finish()
}

fn matcher(args: &GrepArgs<'_>) -> Result<RegexMatcher, grep_regex::Error> {
    RegexMatcherBuilder::new()
        .multi_line(true)
        .unicode(true)
        .octal(false)
        .fixed_strings(args.literal.unwrap_or(false))
        .case_insensitive(args.ignore_case.unwrap_or(false))
        .line_terminator(Some(b'\n'))
        .ban_byte(Some(0))
        .build_many(&[args.pattern])
}

/// The files that `glob` names. A `!` in front leaves them out instead, and `./` in front means nothing.
fn overrides(glob: Option<&str>, root: &Path) -> Result<Override, Failure> {
    let Some(glob) = glob.filter(|glob| !glob.is_empty()) else {
        return Ok(Override::empty());
    };
    let (mark, mut rest) = match glob.strip_prefix('!') {
        Some(rest) => ("!", rest),
        None => ("", glob),
    };
    while let Some(shorter) = rest.strip_prefix("./") {
        rest = shorter;
    }
    let mut builder = OverrideBuilder::new(root);
    builder
        .add(&format!("{mark}{rest}"))
        .and_then(|builder| builder.build())
        .map_err(|error| Failure::Told(format!("rg: {error}")))
}

/// A search over one file or many.
struct Search<'a> {
    stop: &'a Stop<'a>,
    matcher: RegexMatcher,
    list: MatchList,
    /// No later line changes the answer.
    is_complete: bool,
    /// What could not be read, one line for each.
    problems: Vec<String>,
}

impl Search<'_> {
    fn folder(
        &mut self,
        site: &Site<'_>,
        start: &AllowedPath,
        overrides: Override,
        mut searcher: Searcher,
    ) -> Result<(), Failure> {
        let root = Folder::open(&start.real).map_err(|error| Failure::Told(format!("rg: .: {error}")))?;
        let options = WalkOptions {
            own_ignore_file: ".rgignore",
            require_git: true,
            overrides,
        };
        for entry in walk(site, &start.real, options)? {
            self.stop.check()?;
            match entry {
                Ok(entry) if entry.file_type().is_some_and(|kind| kind.is_file()) => {
                    let path = below(&start.real, entry.path());
                    let file = root.file(path, OFlags::RDONLY);
                    let is_gone = |error: &io::Error| error.kind() == io::ErrorKind::NotFound;
                    if !file.as_ref().is_err_and(is_gone) {
                        self.file(&mut searcher, file, &path.to_string_lossy())?;
                    }
                }
                Ok(_) => {}
                Err(error) => {
                    if let Some((path, error)) = unreadable(error) {
                        self.report(&below(&start.real, &path).to_string_lossy(), &error);
                    }
                }
            }
            if self.is_complete {
                break;
            }
        }
        Ok(())
    }

    fn file(&mut self, searcher: &mut Searcher, file: io::Result<File>, path: &str) -> Result<(), Failure> {
        let result = file.and_then(|file| {
            let reader = StoppableReader {
                file,
                stop: self.stop,
            };
            let lines = Lines {
                list: &mut self.list,
                is_complete: &mut self.is_complete,
                path,
            };
            searcher.search_reader(&self.matcher, reader, lines)
        });
        // A stopped search ends with an error of the reader; the stop itself is the reason that counts.
        self.stop.check()?;
        if let Err(error) = result {
            self.report(path, &error);
        }
        Ok(())
    }

    fn report(&mut self, path: &str, error: &io::Error) {
        if self.problems.len() < MAX_PROBLEMS {
            self.problems.push(format!("rg: ./{path}: {error}"));
        }
    }

    /// An answer that leaves out a file must not look complete. So the call fails when one could not be read, unless
    /// the limit had ended the search anyway.
    fn finish(self) -> Result<ToolOutput, Failure> {
        if self.problems.is_empty() || self.is_complete {
            Ok(listing(self.list.finish()))
        } else {
            Err(Failure::Told(self.problems.join("\n")))
        }
    }
}

/// Reads a file until the call has to stop.
struct StoppableReader<'a> {
    file: File,
    stop: &'a Stop<'a>,
}

impl Read for StoppableReader<'_> {
    fn read(&mut self, buffer: &mut [u8]) -> io::Result<usize> {
        self.stop.check().map_err(|_| io::Error::other("stopped"))?;
        self.file.read(buffer)
    }
}

/// Hands the lines of one file to the answer.
struct Lines<'a> {
    list: &'a mut MatchList,
    is_complete: &'a mut bool,
    path: &'a str,
}

impl Lines<'_> {
    /// Returns whether the search goes on.
    fn push(&mut self, number: Option<u64>, bytes: &[u8], is_match: bool) -> bool {
        let line = FoundLine {
            path: self.path,
            number: number.unwrap_or_default(),
            text: &String::from_utf8_lossy(bytes),
            is_match,
        };
        *self.is_complete = self.list.push(line).is_break();
        !*self.is_complete
    }
}

impl Sink for Lines<'_> {
    type Error = io::Error;

    fn matched(&mut self, _: &Searcher, found: &SinkMatch<'_>) -> io::Result<bool> {
        Ok(self.push(found.line_number(), found.bytes(), true))
    }

    fn context(&mut self, _: &Searcher, found: &SinkContext<'_>) -> io::Result<bool> {
        Ok(self.push(found.line_number(), found.bytes(), false))
    }
}
