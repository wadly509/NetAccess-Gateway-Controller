-- A gateway whose clock is months or years off (a Raspberry Pi without a
-- real-time clock) overflows an integer of milliseconds.
ALTER TABLE gateways ALTER COLUMN clock_skew_ms TYPE bigint;

-- Sent by the gateway when it adopts the controller, to recognize the machine.
ALTER TABLE gateways
	ADD COLUMN hostname text,
	ADD COLUMN wan_mac  macaddr;
