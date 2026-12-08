-- Why a gateway refused its site's config (config.ack with ok false), until
-- it applies one (docs/controller-konsepsyon.md, section 3.3).
ALTER TABLE gateways ADD COLUMN config_error text;
