# The seven stations

Proofmill moves work through seven stations. The board should let someone follow one job across the page or look down a column to see what has stopped there. The same numbers, names and signs appear on the job page so a reader can find the evidence for that step.

## Colour and type

The ground is a cool grey (`#f2f5f7`), with white for active work and dark blue ink (`#13242e`). In dark mode the ground is `#10171c` and the ink is `#eaf2f6`. A deep blue strip carries the station numbers and names. A check signs off a step. A blue ring marks work in progress, an amber diamond marks a wait and a red cross marks a failure. The row states the result in words.

The opening sentence uses the system sans family at a heavy weight, with close spacing and a slightly condensed width where available. Its size follows the screen. The rest of the page uses the same family at reading size. Job keys, station numbers and commands use the system monospace face.

## Reading the board

The headline counts recent jobs that need a person. The list starts with broken merges and gives a next step for each job. The approval link counts plans awaiting review. The filters below count jobs by their factory state.

Jobs in progress and jobs needing attention keep their stations. A red cross at Merge with “Broken after merge” means the change landed and the target branch failed its checks. The job page keeps the merge time and the evidence from the branch.

Ordinary merged and closed jobs use one short row on a desktop and two lines on a phone. Rework counts stay visible. A job key opens the full history and request links.

## Reading the proof

The job starts with its scope, state and reason. The stations lead to attempts and their evidence. Failed output opens immediately. The plan sits beside the evidence on a wide screen and follows it on a phone. Cost and model use share a separate row below. Reporting a revert is a secondary action with its consequence beside it. One line gives the record count and opens the audit history.

## Open questions

Each queue row needs the outcome after merge and the current repair status. The attention list supplies at most five recent jobs and is absent on filtered views. A job also needs its ticket title before planning and a short local time or age from the server.

Check the station numbers at intermediate widths, the two-line rows with long keys and reworks, and the space around short attempts. In dark mode, check whether a broken Merge stands out on both pages.
