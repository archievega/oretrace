# Local TUN owner

The privileged launchd helper continues to verify the owner's UID and live
code signature. One explicit installation pins a separate, unprivileged,
versioned copy of the session engine. A client update reuses that copy.
Replacing the pinned engine or system service requires explicit authorization.

The v1 client sends a saved profile ID, store directory and probe URL over
an inherited pipe. Only the owner reads the device descriptor. The owner
revalidates the stored profile, keeps the network lease through teardown,
and cancels on EOF. Failed installation must leave the previous registration
usable. No system changes or prompt are allowed during an active session.

An interactive client can advertise switching in that initial request.
Only after the owner acknowledges support may it send additional profile IDs
on the same pipe. The owner reloads the requested ID from the saved store.
The v3 entry point is required when local split rules exist, so an
outdated owner cannot silently ignore them. Rules are local to the account
and fixed for the lifetime of a TUN session.

The worker receives only owner-built plans over stdin. Its temporary routing
table exposes a candidate only to the authenticated preflight listener.
After HTTP and DoH succeed, it changes the rules for new connections and
holds the old handlers until the owner confirms a fresh TUN GET. On failed
verification the owner restores the old routes. A wake or route transition
cancels candidate checks. In-flight connections drain on their original
outbound. The helper and the privileged control protocol stay unchanged.

Start HTTP and DNS checks together before installing routes. Both must
succeed. Only a separate, fresh GET through the new tunnel may mark it online.
Measure the steps without logging destinations, profiles or credentials.
Exercise migration and process lifetime with disposable files and subprocesses,
and test the connection sequence on loopback with simulated interfaces.
