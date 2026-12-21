# 0218. The timing gate calibrates its processor slowdown

Date: 2026-12-21

## Context

The interface's timing budget (0008) is measured with the processor
slowed four times. The gate slowed it four times relative to the machine
it ran on, so a slower runner measured itself: on hosted CI runners the
YAML editor's screen read 2004-2112 ms against its 2000 ms, where the
project's own runner gives about 1760 ms. Lighthouse calibrates its
slowdown to a benchmark of the host, and Chrome DevTools bisects the
slowdown until the slowed benchmark meets a target score.

## Decision

- The gate slows the processor to the reference machine slowed four
  times. Before its tests it runs Lighthouse's benchmark in the browser
  it tests with, and bisects the Chrome DevTools Protocol rate until the
  slowed score is the reference's score divided by four; the rate is
  logged.
- The reference is the project's runner, in the browser build the tests
  pin (`web/scripts/cpu-calibrate.ts`). A new browser build is measured
  again (`MINOSD_TIMING_RATE=4` fixes the rate for that).
- A runner slower than the target without any slowdown fails the gate
  and says so.

## Consequences

- The limits keep their meaning on any runner, and a slow runner no
  longer reads as slow code.
- The calibration adds about 15 s to the gate.
- The benchmark is single-threaded script and memory work: it does not
  model the GPU, the disk or the number of cores.
