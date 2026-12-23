//! The cases of the measurement, as `load.go` has them. Every run is a task on a pool of threads.

use std::hint::black_box;
use std::sync::Arc;
use std::thread;
use std::time::{Duration, Instant};

use rustix::time::{ClockId, clock_gettime};
use tokio::runtime::Builder;
use tokio::time::sleep_until;

use crate::Failure;
use crate::kernel::{HISTORY_KB, Kernel, Run};

/// One case with many runs.
pub struct Load {
    /// The name of the case.
    pub name: &'static str,
    /// How many runs there are.
    pub runs: usize,
    /// The size of the transcript of a run.
    pub history_kb: usize,
    /// The mean time between two turns of a run.
    pub wait: Duration,
}

/// The cases, the same as `loads` in `load.go`.
pub static LOADS: [Load; 3] = [
    Load {
        name: "steady-200k",
        runs: 4000,
        history_kb: 200,
        wait: Duration::from_millis(2000),
    },
    Load {
        name: "loaded-200k",
        runs: 4000,
        history_kb: 200,
        wait: Duration::from_millis(500),
    },
    Load {
        name: "many-24k",
        runs: 20000,
        history_kb: 24,
        wait: Duration::from_millis(10_000),
    },
];

/// Turns begin at `start`, and those that end between `from` and `end` are measured.
#[derive(Clone, Copy)]
struct Span {
    start: Instant,
    from: Instant,
    end: Instant,
}

const SAMPLE_EVERY: Duration = Duration::from_millis(250);

impl Load {
    /// Runs the case and returns its metrics as JSON.
    pub fn measure(&self, kernel: Kernel, window: Duration, cores: usize) -> Result<String, Failure> {
        let kernel = Arc::new(kernel);
        let pool = Builder::new_multi_thread()
            .worker_threads(cores)
            .enable_time()
            .build()?;
        let base = Memory::read()?.now;

        let limit = self.history_kb << 10;
        let built: Vec<_> = (0..self.runs)
            .map(|n| {
                let kernel = Arc::clone(&kernel);
                pool.spawn(async move { kernel.new_run(n, limit) })
            })
            .collect();
        let runs = built
            .into_iter()
            .map(|task| pool.block_on(task))
            .collect::<Result<Vec<Run>, _>>()?;

        let start = Instant::now();
        let from = start + self.wait * 3 / 2;
        let span = Span {
            start,
            from,
            end: from + window,
        };
        let wait = self.wait;
        let tasks: Vec<_> = runs
            .into_iter()
            .map(|run| pool.spawn(live(Arc::clone(&kernel), run, wait, span)))
            .collect();

        thread::sleep(span.from.saturating_duration_since(Instant::now()));
        let before = processor_time();
        let (mut total, mut samples, mut peak) = (0_u64, 0_u32, 0_u64);
        while Instant::now() < span.end {
            thread::sleep(SAMPLE_EVERY.min(span.end.saturating_duration_since(Instant::now())));
            let now = Memory::read()?.now;
            total += now;
            samples += 1;
            peak = peak.max(now);
        }
        let used = processor_time() - before;

        let mut turns: Vec<u32> = Vec::new();
        for task in tasks {
            turns.extend(pool.block_on(task)??);
        }
        let highest = Memory::read()?.highest;
        if turns.is_empty() || samples == 0 {
            return Err("no turn ended in the window".into());
        }
        turns.sort_unstable();
        // share is in thousandths
        let at = |share: usize| f64::from(turns[(turns.len() * share / 1000).min(turns.len() - 1)]) / 1e6;
        let mb = |kb: u64| kb as f64 / 1024.0;
        let count = turns.len() as f64;
        Ok(format!(
            "{{\"turns\":{},\"turns_per_s\":{:.3},\"cpu_ms_per_turn\":{:.3},\"own_work_p50_ms\":{:.3},\
             \"own_work_p99_ms\":{:.3},\"own_work_p999_ms\":{:.3},\"resident_base_mb\":{:.3},\
             \"resident_mean_mb\":{:.3},\"resident_peak_mb\":{:.3},\"resident_highest_mb\":{:.3},\
             \"resident_kb_per_run\":{:.3}}}",
            turns.len(),
            count / window.as_secs_f64(),
            used.as_secs_f64() * 1000.0 / count,
            at(500),
            at(990),
            at(999),
            mb(base),
            mb(total) / f64::from(samples),
            mb(peak),
            mb(highest),
            peak.saturating_sub(base) as f64 / self.runs as f64,
        ))
    }
}

/// The task of one run. It returns the own work of its measured turns in nanoseconds, and keeps the
/// transcript until the case ends.
async fn live(kernel: Arc<Kernel>, mut run: Run, wait: Duration, span: Span) -> Result<Vec<u32>, Failure> {
    let mean = wait.as_nanos() as u64;
    let mut own = Vec::new();
    let mut due = span.start + Duration::from_nanos(run.next_random() % mean);
    while due < span.end {
        sleep_until(due.into()).await;
        let began = Instant::now();
        kernel.turn(&mut run)?;
        let ended = Instant::now();
        if ended >= span.from && ended < span.end {
            own.push(u32::try_from((ended - began).as_nanos()).unwrap_or(u32::MAX));
        }
        due = ended + wait / 2 + Duration::from_nanos(run.next_random() % mean);
    }
    sleep_until(span.end.into()).await;
    Ok(own)
}

/// How many times an operation runs between two looks at the clock.
const BATCH: u32 = 32;

/// Measures each operation alone and returns the metrics as JSON.
pub fn measure_operations(kernel: &Kernel, window: Duration) -> Result<String, Failure> {
    let mut run = kernel.new_run(1, HISTORY_KB << 10);
    let period = window / 5;
    let read = time_operation(period, || {
        black_box(kernel.read()?);
        Ok(())
    })?;
    let assemble = time_operation(period, || {
        black_box(kernel.assemble(&run));
        Ok(())
    })?;
    let request = kernel.assemble(&run);
    let send = time_operation(period, || {
        kernel.send(&request);
        Ok(())
    })?;
    drop(request);
    let mut number = 0;
    let seal = time_operation(period, || {
        number += 1;
        black_box(kernel.seal(run.id, number)?);
        Ok(())
    })?;
    let turn = time_operation(period, || kernel.turn(&mut run))?;
    Ok(format!(
        "{{\"read_us\":{read:.3},\"assemble_us\":{assemble:.3},\"send_us\":{send:.3},\"seal_us\":{seal:.3},\
         \"turn_us\":{turn:.3}}}"
    ))
}

/// Repeats an operation for a while and returns its processor time in microseconds.
fn time_operation(
    period: Duration,
    mut operation: impl FnMut() -> Result<(), Failure>,
) -> Result<f64, Failure> {
    for _ in 0..BATCH {
        operation()?;
    }
    let before = processor_time();
    let began = Instant::now();
    let mut count = 0_u32;
    while began.elapsed() < period {
        for _ in 0..BATCH {
            operation()?;
        }
        count += BATCH;
    }
    Ok((processor_time() - before).as_secs_f64() * 1e6 / f64::from(count))
}

/// Returns the processor time this process has used, in all threads.
fn processor_time() -> Duration {
    let t = clock_gettime(ClockId::ProcessCPUTime);
    Duration::from_nanos(t.tv_sec as u64 * 1_000_000_000 + t.tv_nsec as u64)
}

/// The resident memory of this process in KiB: now, and at its highest.
struct Memory {
    now: u64,
    highest: u64,
}

impl Memory {
    fn read() -> Result<Self, Failure> {
        let status = std::fs::read_to_string("/proc/self/status")?;
        let field = |name: &str| -> Result<u64, Failure> {
            let rest = status
                .lines()
                .find_map(|line| line.strip_prefix(name))
                .ok_or("no resident memory")?;
            Ok(rest
                .split_whitespace()
                .next()
                .ok_or("no resident memory")?
                .parse()?)
        };
        Ok(Self {
            now: field("VmRSS:")?,
            highest: field("VmHWM:")?,
        })
    }
}
