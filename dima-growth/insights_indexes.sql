-- Last reported activity can predate both selected windows. Keep the two
-- growth_events feeds separate so an idle acquisition feed has a cheap lookup.
CREATE INDEX IF NOT EXISTS growth_acquisition_received ON growth_events(received_at DESC)
    WHERE type IN ('visit','signup','link');
CREATE INDEX IF NOT EXISTS growth_runtime_received ON growth_events(received_at DESC)
    WHERE type IN ('module_used','stream_ended');
CREATE INDEX IF NOT EXISTS growth_enrollment_received ON growth_enrollment_events(received_at DESC);
CREATE INDEX IF NOT EXISTS growth_metrics_received ON growth_module_metrics(received_at DESC);
CREATE INDEX IF NOT EXISTS growth_product_received ON growth_product_events(received_at DESC);
CREATE INDEX IF NOT EXISTS growth_commercial_received ON growth_commercial_events(received_at DESC);

CREATE INDEX IF NOT EXISTS growth_module_last_use ON growth_events(module, occurred_at DESC)
    WHERE type='module_used';
CREATE INDEX IF NOT EXISTS growth_module_last_save ON growth_enrollment_events(module, occurred_at DESC)
    WHERE type='feature_configured';
