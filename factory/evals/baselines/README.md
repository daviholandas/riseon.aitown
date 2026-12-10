# Live eval baselines

`live.json` holds the reviewed result of the last accepted live run (`make factory-eval-live`, then
`python -m evals compare <report> --update-baseline`). A PR that changes `factory/profiles/**`, model ids or
`factory/config/**` must attach a fresh live report and the output of `python -m evals compare` against this baseline.
Updating the baseline is part of that PR and is `sensitive` (human merge).
