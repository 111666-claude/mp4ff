### Added

- `File.TrackOffsetReport` reports the read-only audio-minus-video presentation start and end offset of
  every fragment of two tracks, from their timescales, tfdt, sample durations, composition offsets and edit
  lists, with flags for B-frame reordering, empty and missing tracks, a missing tfdt, tfdt wraparound,
  discontinuities and time overflow.
