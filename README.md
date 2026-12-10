# channel-manager

Channel manager for ArabiaBeds: connects hotel property management systems (sources) to the sales channels that sell their rooms (targets).

It receives rates and availability pushed by a source, keeps them in its own database, applies them to a target, and relays the target's bookings back to the source as reservations.

The first source is the Kwentra PMS (through the internal webhook forwarder, Push Hub) and the first target is the Juniper booking engine. Each source and each target is an adapter behind a shared core, so more of either can be added later.
