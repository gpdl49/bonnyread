# RDM-015 plug-in host spike report

Copy to `$BB_THREAD_STORAGE/report.md` after running `./scripts/run-measurements.sh`.

**Evidence level:** Harness implemented; fill numbers from script output.

See [README.md](./README.md) for commands.

## Rust guest

Not built after one retry (wasm32 `core` crate error with Homebrew cargo). Go wasip1 guests only.

## Provisional recommendation

Custom Bonny ABI on wazero for the production host; Extism as optional authoring toolchain only. See full template in thread notes when measurements complete.