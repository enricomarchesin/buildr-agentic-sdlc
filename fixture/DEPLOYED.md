# fixture/DEPLOYED.md

Which build runs in the house, since when, and how its soak went. The rules are in
`README.md`, Deployment: one build at a time, accepted after its soak, rolled back if it
fails.

## Now

| | |
|---|---|
| Build | `team-20261219t023239z-301c`, H6: Mistral 5 Nemochonk Flash leading a team of Qwen 4 35B-A3B agents, spec 1.1, no cloud model in it; every machine check passed, and preferred on code to the build before it |
| Running since | 19 December 2026, 18:50:25 UTC |
| Soak | under way |
| Accepted | not yet |
| Before it | `team-20261207t205648z-2f39`, accepted 15 December 2026 after its first day, ran from 14 to 19 December; kept on the Pi as `/usr/local/bin/heatctl.2f39`, to roll back to. `heatctl.7d99`, `heatctl.0559` and `heatctl.c300` remain |
| Known before the soak | its lead was still editing and testing when its time ran out, so the tree is as the lead left it; the hidden checks passed on that tree three times over. Nobody has read its code for faults the checks cannot see. Its status socket is named after the user that runs it, so `status` runs as the service's user |

## The house it runs in

| | |
|---|---|
| Controller host | a Raspberry Pi, running `heatctl` as a systemd service, logging to journald, forwarded by rsyslog |
| Broker | Mosquitto, on the Home Assistant host |
| Relays | two Shelly 1 Mini Gen3, firmware 2.0.3, one per zone; `auto_off` set by hand to 1800 s on each, the hard limit |
| Sensors | Zigbee through Zigbee2MQTT 2.14.3: two Shelly BLU H&T Display ZB (studio, bedroom), one Sonoff SNZB-02D (bathroom, since 8 November) |
| Zones | `day`: studio and bedroom; `bath`: bathroom |
| Targets | 19.0, the studio 21.5 on weekdays from 09:00 to 13:00 and 14:30 to 19:30 (21.0 until 12 November); the bedroom 17.0 from 09:00 to 21:00 every day (from 08:00 between 10 and 12 November) and 18.3 at night since 16 November (19.0 before); hysteresis 0.3 since 8 November |

## The soak of `c300`

The build did what the spec says throughout. Every problem in the soak was the house's.

| When (UTC) | What happened |
|---|---|
| 6 Nov 22:57 to 8 Nov 16:37 | The sensors went silent for hours at a time, so rooms lost their temperature and zones were held off (F4.AC4). Their Zigbee parent was a bulb switched off at the wall, Zigbee2MQTT re-sent cached temperatures with every message, and the sensors reported once an hour. Fixed in the house, as `README.md`, Zigbee sensors, describes |
| 8 Nov 16:36:56 | The day relay switched on by hand; `heatctl` switched it off in the same second, a mismatch it corrects. Stopped at 16:37:31 so the heating could run by hand, bounded by the relay's own timer; started again at 18:56:38. A choice, to heat a room the house had left blind, not an intervention the build needed |
| 8 Nov 17:01 to 21:08 | The house repaired: the sensors re-paired through an always-powered router, temperature reporting every 5 minutes at most, `cache_state` off, the bathroom's presence sensor replaced by a thermometer, hysteresis 0.3 |
| 8 Nov 21:08 to 10 Nov 18:04 | No restart, no mismatch, no stale studio or bedroom sensor. Seven heating runs of 17 to 32 minutes, each on at the target less 0.3 and off at the target plus 0.3; five from the bedroom, two from the studio's weekday schedule. Every schedule entry applied on time |
| 9 Nov 17:38 and 18:21 | The studio's sensor moved twice: where it was, it read warm |
| 9 Nov 20:30 to 10 Nov 16:58 | The bathroom's sensor did not keep its 5-minute reporting, set again on 10 November: twelve times its reading went stale, the bath zone held off for about 14 minutes each time. No heat was needed there |

## The soak of `0559`

No wrong decision, no restart the build caused, and no error event outside a deliberate test.

| When (UTC) | What happened |
|---|---|
| 12 Nov 14:43 | Deployed. Both relays reported off, `startup_grace` waited out, all three rooms read by 14:47; the unit runs it with one drop-in for its socket path, `HEATCTL_SOCKET=/run/heatctl/heatctl.sock` |
| 13 Nov, 14 Nov, 15 Nov | Five heating runs of 22 to 40 minutes, each on at the target less 0.3 and off at the target plus 0.3: two from the studio's weekday schedule at 21.5, three from the bedroom's 19.0 overnight and early in the morning, with the studio on the same relay following the bedroom (B5) |
| 13 Nov 22:41 to 22:45 | The broker stopped on purpose for about four minutes, no zone heating. `heatctl` kept running, logged the disconnect, tried to send each relay's state every 30 s and logged each failure (B8), and on reconnecting resubscribed and sent both relays their state within seconds (R2, F6.AC1) |
| 12 to 15 Nov | The bath relay dropped off the network for a second fifteen times. `heatctl` reported it `unknown`, held the zone off for that moment, and cleared it on the relay's own report; no heating was affected. `c300` sends the state again instead; both are within the spec |
| 15 Nov 09:55 | Restarted by hand to load a Sunday override for the studio, a schedule change, not a fault; in control two minutes later, after `startup_grace` |

No sensor went stale: the longest gap between readings was 10 minutes, inside `stale_after`.

## The soak of `7d99`

No wrong decision in 76 hours, and no restart the build caused.

| When (UTC) | What happened |
|---|---|
| 15 Nov 17:59 | Deployed. The first control cycle at 18:00:57 found all three rooms, left both relays off and reported no zone degraded. The day's Sunday afternoon override and its scheduled cleanup were removed before the soak started |
| 15 to 18 Nov | Nine heating runs of 26 to 44 minutes, each on at or below the target less 0.3 and off at the target plus 0.3: three from the studio's weekday schedule at 21.5, six from the bedroom at night, with the studio on the same relay following the bedroom (B5). The relay's timer renewed every 5 minutes while on (B9) |
| 16 Nov 11:13 to 11:17 | The broker stopped on purpose for three and a half minutes, no zone heating. `heatctl` kept running on its last readings, tried to reconnect after 1, 2, 4, 8 and 16 s and then every 30 s, and on reconnecting sent both relays their state (R2, F6.AC1) |
| 16 Nov 21:06 | Restarted by hand to load the bedroom's new night target, 18.3; a schedule change, not a fault |
| 17 Nov 02:59 to 10:04 | Zigbee2MQTT lost its coordinator, a network-attached adapter, and stopped retrying; no readings for 7 hours, until it was restarted by hand. After `stale_after` every room was stale and both zones held off (F4.AC4); each room came back on its first reading, and the studio's late morning run started in the same second. The house was cold until then |
| 17 Nov 15:40 | The day relay switched on by hand, no zone heating. `heatctl` saw the mismatch after its 30 s confirmation timeout and switched it off again (B8) |
| 15 to 18 Nov | A relay dropped off the network for under a second ten times, nine of them the bath relay. `heatctl` sent its state again as each came back, as `c300` does; no heating was affected |

Not seen in the house: a relay switched off by hand during a run, and the relay's own timer
ending a run after the broker or `heatctl` has gone (B9, F5.AC6). Both need a run in progress
and someone at the house; the hidden checks cover the timer.

## Known in the house

- Zigbee2MQTT reaches its coordinator over the network, on another subnet from Home Assistant.
  On 17 November that path failed for 7 hours and Zigbee2MQTT gave up after a few minutes of
  retries; short adapter faults on 18 November recovered by themselves in seconds. A Home
  Assistant automation now alerts when Zigbee2MQTT has been down for 5 minutes, in the daytime
  only; a night outage is reported at 08:30 if it is still down.

- The bathroom's Sonoff SNZB-02D loses its temperature reporting setting each time it rejoins
  the network, and falls back to about one report an hour when the room is steady, so the bath
  zone is held off for about a quarter of an hour, roughly once an hour. Zigbee2MQTT still lists
  the setting and does not send it again. The setting held for 22.5 hours and for 5 hours, each
  time until a rejoin. The other two sensors rejoin as often and keep theirs.
  **Fixed 11 November 2026**: a Home Assistant automation sends the setting again a few seconds
  after each rejoin, while the sensor is still awake. Tested on a rejoin forced by taking the
  battery out: the setting accepted 4 seconds after it, then a steady room reported every 5
  minutes. Why the sensors rejoin, often several within minutes, is not known: the router they
  share, or the coordinator, rather than the bathroom's signal.

## The soak of `2f39`

No wrong decision in its first day, and no restart. Accepted on 15 December after 23 hours, shorter than the soaks
before it (three to four days). In that time the bath zone never called for heat, so this build has not yet
heated it, and the broker never disconnected.

| When (UTC) | What happened |
|---|---|
| 14 Dec 11:53 | Before the switch: both relays' own off timers read back from the relays, 1,800 s on each; both zones off, no demand; the live configuration validated by the new build |
| 14 Dec 11:54:02 | Deployed. The build before it sent `off` to both relays and stopped; this one connected to the broker in the same second. The unit runs it with one more drop-in: it takes its configuration as a flag, `heatctl run -config <file>` |
| 14 Dec 11:56:02 | First control cycle, as `startup_grace` ended: the studio read, the bedroom and the bathroom not yet, both zones off, the bath zone degraded |
| 14 Dec 11:58 | All three rooms read, no zone degraded |
| 14 Dec 12:34 to 13:19 | All three temperature sensors silent, the house's fault and not the build's. `heatctl` kept each last reading for `stale_after`, 45 minutes, then dropped the rooms' temperatures and held both zones off for about five minutes (F4.AC4); in control again by itself when readings came back. The cause is not known: the sensors' parent is an always-powered router, and a test the same evening, the studio's bulbs off at the wall for an hour, showed the sensors do not need them |
| 14 Dec 13:30 to 14:01 | First heating run: the studio's schedule moved its target to 21.5 with the room at 20.75; the day zone on in that cycle, the command renewed every five minutes, off after 31 min 40 s |
| 14 Dec, first five hours | The bath relay dropped off the network eleven times, for seconds to a minute; `off` sent at each return |
| 14 Dec 19:25 to 20:27 | The studio's two bulbs switched off at the wall on purpose: the three temperature sensors reported on their five-minute beat throughout |
| 14 Dec 20:27 to 15 Dec 09:41 | No restart, no sensor stale; the longest gap in a temperature sensor's reports 19 minutes. Two heating runs of the day zone, 31 and 35 minutes, each off at the top of the band. The bath relay dropped off the network 95 times, about seven an hour, `off` sent at each return |
| 15 Dec 09:48:28 | The bath relay reported itself on with nothing calling for heat. `heatctl` waited out `confirm_timeout`, 30 seconds, logged the mismatch and sent `off` (B8) |
| 15 Dec 10:31 | Read last before accepting: no restart, 2,196 control cycles, five heating runs of the day zone of 26 to 35 minutes, no sensor stale since the first afternoon. The bath relay had dropped off the network 111 times, `off` sent at each return |

## The soak of `301c`

Under way.

| When (UTC) | What happened |
|---|---|
| 19 Dec 18:45 | Before the switch: both relays' own off timers read back from the relays, 1,800 s on each; both zones off, no demand; the live configuration validated by the new build |
| 19 Dec 18:50:25 | Deployed. The build before it sent `off` to both relays and stopped; this one connected to the broker in the same second. The unit runs it with its own drop-in: `heatctl run --config <file> --runtime-dir=/run/heatctl` |
| 19 Dec 18:52:11 | First control cycle, 1 min 46 s after the start, once every room had a temperature and before `startup_grace` ended: no zone degraded, no demand, `off` sent to both relays |
