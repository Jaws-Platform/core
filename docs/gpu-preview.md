# Preview GPU jobs offline

Use the [Contract 0.20.0 GPU declarations](https://github.com/Jaws-Platform/contract/blob/v0.20.0/docs/gpu.md). Set `OWNER` and `PROJECT` to trusted and project checkouts respectively. Each accepts a repository root or an explicit HCL entry. Set `IMAGE` to the immutable trainer digest in `sha256:` form.

```sh
jaws core job preview --platform "$OWNER" --project "$PROJECT" \
  --job qualify --image-digest "$IMAGE"

jaws core job preview --platform "$OWNER" --project "$PROJECT" \
  --job train --image-digest "$IMAGE" --compute-profile single-spot \
  --snapshot s42 --config experiments/run-42.json \
  --wall-time 100m --gpu-time 80m --retries 2 --plan review.json
```

The JSON report is an offline policy review. Exit code zero means local checks succeeded. `dispatchable` stays false. The `--plan` path is optional and must be new. The output identifies unverified inputs and the human approval requirement. Never submit this file as a spending authorization.

Use a tracked JSON object under `experiments/`, up to 1 MiB, matching the exact bytes at HEAD. The report includes the commit and file hash. The trainer schema, runtime, immutable data, cost and restore evidence still require independent verification.

The profile fixes the market and the owner’s ceilings. Durations take a positive integer followed by `s`, `m` or `h`. Omit a limit to inherit its ceiling. Spot takes `--retries 0` to disable recovery. On-Demand rejects `--retries` and requires review after eligible capacity loss. Qualification only accepts the image digest as a job input. The owner fixes its profile and the shared allowance across both phases.
