# Design

## World

Dark technical console for a local proxy operator. Near-black blue-gray surfaces, restrained cyan for live/primary state, amber for warnings, red for failures. Dense but breathable operational layout.

## Typography

System sans for UI; monospace only for endpoints, IDs, counts and code. Tabular numerals for metrics.

## Structure

Persistent narrow navigation on desktop, top bar on mobile. Overview opens with service health and four real counters. Protocol results use a scannable table. Client configuration uses copyable code blocks. Creating accounts, channels, and keys happens in the native `<dialog>`; deletions confirm there with focus on the safe action, and focus returns to the trigger on close.

## States

Loading skeletons, offline/error banner with retry, empty report state, authenticated and unauthenticated states. All controls keyboard accessible with visible focus.

## Signature

A compact live status rail: service state, last refresh and cache state remain visible while moving between overview, protocols and connection sections.
