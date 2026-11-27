### Added

- `File.ProtectionPlan` and `ProtectionPlanBuilder` give a read-only, per-sample common-encryption
  plan for a track by expanding the `tenc` defaults with the `sbgp`/`sgpd` seig mappings, including
  key rotation across fragments. `SbgpInsideFragmentIndex` builds fragment-local group indices.
- `TrafBox.ParseReadSenc` accepts `seig` sbgp boxes with more than one entry, resolving the per-sample
  IV size from all referenced sgpd entries instead of only the first one.
