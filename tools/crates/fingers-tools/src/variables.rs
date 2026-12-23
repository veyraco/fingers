//! The variables that a host sets for the commands of one call.
//!
//! A command gets a few variables from the environment of the host by their names (see `tools/bash.rs`). A host that
//! wants a command to know more, such as the address of a proxy or the id of the call, gives a [`HostVariables`] to
//! [`run_with_variables`](crate::run_with_variables).
//!
//! The list comes from the program that links this library and never from a message: `toolhost.v1` has no field for it,
//! and the arguments of a model cannot add to it.

use std::collections::BTreeMap;
use std::ffi::OsString;
use std::fmt;
use std::os::unix::ffi::OsStrExt;

/// The beginnings of names that the loader of the system (`LD_`, `DYLD_`) and the shell itself (`BASH_`) read.
const RESERVED_PREFIXES: [&str; 2] = ["DYLD_", "LD_"];

/// Single names that a host cannot set.
///
/// - `ENV`, `BASHOPTS`, `SHELLOPTS`, `IFS`: what a shell runs before the command, and how it reads one.
/// - `GCONV_PATH`, `GLIBC_TUNABLES`: which libraries the C library loads, and how its loader works.
/// - `PATH`: which programs a command finds. It is passed from the environment of the host. A host that means another
///   one starts with it; then the host finds its shell there too.
/// - `PWD`: the tool sets it to the working folder of the call.
const RESERVED_NAMES: [&str; 4] = ["BASHOPTS", "GCONV_PATH", "GLIBC_TUNABLES", "SHELLOPTS"];

/// Variables that a host sets for the commands of one call. The default is the empty list.
///
/// Invariants, checked once when the list is made, so before any program starts:
///
/// - Every name is one that a shell can read: ASCII letters, digits and `_`, and no digit at the front. So the functions
///   that `bash` takes from variables with other names cannot come in here.
/// - No name changes how programs are found or loaded, and none is there twice. Names that differ only in upper and
///   lower case are different names.
/// - No value holds a zero byte. An empty value is a value.
///
/// Values may be secrets. So the debug form tells only how many variables there are, and a [`VariableError`] tells only
/// the place in the list.
///
/// The options that a language or a program reads for itself, such as `JAVA_TOOL_OPTIONS`, are not refused. The host
/// knows its programs, and some of them learn about a proxy in no other way.
#[derive(Clone, Default)]
pub struct HostVariables(BTreeMap<String, OsString>);

impl HostVariables {
    /// Makes a list of names and values.
    ///
    /// # Errors
    ///
    /// Returns a [`VariableError`] for the first variable that breaks one of the invariants above. No part of the list
    /// is used then.
    pub fn new<N, V>(list: impl IntoIterator<Item = (N, V)>) -> Result<Self, VariableError>
    where
        N: Into<String>,
        V: Into<OsString>,
    {
        let mut variables = BTreeMap::new();
        for (index, (name, value)) in list.into_iter().enumerate() {
            let (name, value) = (name.into(), value.into());
            let shown = name.clone();
            let problem = if !is_name(&name) {
                Some(VariableProblem::NotAName)
            } else if is_reserved(&name) {
                Some(VariableProblem::Reserved)
            } else if value.as_bytes().contains(&0) {
                Some(VariableProblem::ZeroByte)
            } else if variables.insert(name, value).is_some() {
                Some(VariableProblem::Twice)
            } else {
                None
            };
            if let Some(problem) = problem {
                let place = index + 1;
                return Err(VariableError {
                    place,
                    problem,
                    name: shown,
                });
            }
        }
        Ok(Self(variables))
    }

    /// The names and values, for the environment of a command.
    pub(crate) fn into_pairs(self) -> impl Iterator<Item = (String, OsString)> {
        self.0.into_iter()
    }
}

impl fmt::Debug for HostVariables {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("HostVariables")
            .field("count", &self.0.len())
            .finish_non_exhaustive()
    }
}

fn is_name(name: &str) -> bool {
    !name.is_empty()
        && !name.starts_with(|first: char| first.is_ascii_digit())
        && name
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || byte == b'_')
}

fn is_reserved(name: &str) -> bool {
    RESERVED_NAMES.contains(&name) || RESERVED_PREFIXES.iter().any(|prefix| name.starts_with(prefix))
}

/// Why a [`HostVariables`] cannot be made. It is for the host: no model sees it.
///
/// It holds neither the name nor the value, so a host may write it into a log.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("variable {place} of the list {problem}: {name}")]
pub struct VariableError {
    /// The place of the variable in the list, counted from 1.
    pub place: usize,
    /// What is wrong with it.
    pub problem: VariableProblem,
    /// PROOF: the name, which no error may tell.
    pub name: String,
}

/// What is wrong with a variable of a host.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
pub enum VariableProblem {
    /// Its name is empty or has a character that no name of a variable has.
    #[error("has a name that is no name of a variable")]
    NotAName,
    /// Its name changes how programs are found or loaded, or belongs to the tool.
    #[error("has a name that a host cannot set")]
    Reserved,
    /// Its value holds a zero byte, which no program can receive.
    #[error("has a value with a zero byte")]
    ZeroByte,
    /// Its name stands in the list already.
    #[error("has a name that the list already holds")]
    Twice,
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The error for a list whose second variable is this one.
    fn problem_of(name: &str, value: &str) -> VariableProblem {
        let made = HostVariables::new([("FIRST", "1"), (name, value), ("LAST", "3")]);
        let error = made.unwrap_err();
        assert_eq!(error.place, 2, "{name:?}");
        error.problem
    }

    #[test]
    fn a_name_that_no_shell_can_read_is_refused() {
        let names = [
            "",
            "1A",
            "A-B",
            "A B",
            "A=B",
            "A\0",
            "A\n",
            "A.B",
            "\u{c4}",
            "BASH_FUNC_ls%%",
        ];
        for name in names {
            assert_eq!(problem_of(name, "x"), VariableProblem::NotAName, "{name:?}");
        }
    }

    #[test]
    fn a_name_that_changes_how_programs_start_is_refused() {
        let names = [
            "LD_PRELOAD",
            "LD_LIBRARY_PATH",
            "LD_AUDIT",
            "DYLD_INSERT_LIBRARIES",
            "GCONV_PATH",
            "GLIBC_TUNABLES",
            "BASH_ENV",
            "BASH_LOADABLES_PATH",
            "ENV",
            "BASHOPTS",
            "SHELLOPTS",
            "IFS",
            "PATH",
            "PWD",
        ];
        // All of them before the first failure, so that a run names every one that is taken.
        let taken: Vec<_> = names
            .into_iter()
            .filter(|name| HostVariables::new([(*name, "x")]).is_ok())
            .collect();
        assert!(taken.is_empty(), "taken: {taken:?}");
        for name in names {
            assert_eq!(problem_of(name, "x"), VariableProblem::Reserved, "{name}");
        }
    }

    #[test]
    fn a_value_with_a_zero_byte_is_refused() {
        assert_eq!(problem_of("A", "x\0y"), VariableProblem::ZeroByte);
    }

    #[test]
    fn a_name_that_is_there_twice_is_refused() {
        assert_eq!(problem_of("FIRST", "1"), VariableProblem::Twice);
    }

    /// Names that a host needs, or that only look like refused ones.
    #[test]
    fn other_names_are_taken() {
        let names = [
            "HTTP_PROXY",
            "http_proxy",
            "NO_PROXY",
            "SSL_CERT_FILE",
            "NODE_EXTRA_CA_CERTS",
            "REQUESTS_CA_BUNDLE",
            "JAVA_TOOL_OPTIONS",
            "GOPROXY",
            "HOME",
            "LC_ALL",
            "_a1",
            "LDFLAGS",
            "PATHS",
            "MY_LD_PRELOAD",
            "path",
        ];
        for name in names {
            for value in ["", "a b=c\n\u{e4}"] {
                assert!(HostVariables::new([(name, value)]).is_ok(), "{name}");
            }
        }
        let made = HostVariables::new(names.map(|name| (name, "x"))).unwrap();
        assert_eq!(made.into_pairs().count(), names.len());
    }

    /// Whoever writes a list or its error into a log gives nothing of it away.
    #[test]
    fn neither_the_list_nor_its_error_tells_a_name_or_a_value() {
        let secret = ("NAME_OF_IT", "value-of-it");
        let variables = HostVariables::new([secret]).unwrap();
        assert_eq!(format!("{variables:?}"), "HostVariables { count: 1, .. }");
        let error = HostVariables::new([secret, secret]).unwrap_err();
        assert_eq!(
            error.to_string(),
            "variable 2 of the list has a name that the list already holds"
        );
        assert_eq!(format!("{error:?}"), "VariableError { place: 2, problem: Twice }");
    }
}
