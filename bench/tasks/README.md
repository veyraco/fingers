# The measured set

48 jobs as data (`jobs/*.txtar`) and the program `tasks` that runs them through a command it is given and decides each
job without a model. [FX-146](../../docs/built/FX-146.md) explains the jobs, the command and its limits,
[FX-165](../../docs/built/FX-165.md) how a pass is run on another machine.

## What a run may change

Every order ends by saying that nothing outside the working folder is to be changed, and that a folder for temporary
files is named by `TMPDIR`. Each run gets an empty `TMPDIR` of its own, outside the folder that is checked, and it is
removed after the run.

A run that changes something beside its folder is not solved. `why` names up to five paths that are new, changed or
gone, as seen from the working folder and without their content, and `work_check_passed` says whether the check of the
work itself would have passed.

## Results of before and after a change of the form

A result file holds the version of its form in `form`. **Results from before and after the change to form 2 are not set
beside each other**: the order of every job says something else and a run has another environment, so a difference
between them is not one of the two harnesses. A file without `form` is of the earlier form, and `compare` refuses files
of different forms. Measure both sides again.

`total.seconds` is the time of all jobs together and `total.seconds_middle` the middle value of the time of the jobs.
