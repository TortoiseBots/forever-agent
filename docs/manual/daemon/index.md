# The daemon

`forever serve` keeps one character in the world and answers JSON-RPC calls. These pages cover starting it,
calling it, what it can tell you, how it moves the character, and the two logs it keeps.

# Start here

* [forever serve](serve.md) - Run the agent as a session daemon so other programs can drive one logged-in character over a local JSON-RPC socket.
* [RPC basics](rpc-basics.md) - Call a forever serve daemon's methods with the rpc command or any HTTP client, and understand the request envelope, errors and timeouts.

# Reading the world

* [Status and world reads](status-and-world-reads.md) - Read the character's own state and the units, game objects, ground spells, item data and map picture around it.
* [Death and the corpse run](death-and-corpse-run.md) - Read the character's death state and drive a corpse run: release the spirit, find the corpse, run back, reclaim it, accept a resurrect, and run the live death checks.
* [Events and logs](events-and-logs.md) - Read the combat log, the session's ordered event stream and the chat log, with cursors and long-poll waits.

# Driving the character

* [The client brain](brain.md) - Run the client brain on the serving character, cast through its cast port, and read its decisions, holds and spell data.

# Moving

* [Movement](movement.md) - Move the character with straight walks, navmesh routes and follow loops, ask the navmesh what ground is walkable, and check a walk live.
* [Transports](transports.md) - Board a stopped lift, tram or ship, ride it with the transport block on every movement packet, and step off at a stop.
* [Teleports and travel](travel.md) - Move the character with the GM teleport, area triggers, mounts and server-flown taxi flights, and check the map handling live.

# Reference

* [Method index](method-index.md) - Every method a forever serve daemon registers, with its parameters, what it does and the page that explains it.
* [Methods the daemon refuses](not-ported-methods.md) - The old daemon's method names a forever serve session refuses, the reason each gives, and the method or command to use instead.
