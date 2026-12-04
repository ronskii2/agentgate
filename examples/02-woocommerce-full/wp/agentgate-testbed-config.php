<?php
// Loaded from wp-config.php (WORDPRESS_CONFIG_EXTRA). Test bed only.
//
// AgentGate reaches WordPress directly over plain HTTP (http://wordpress inside the
// Compose network, http://localhost:8081 from the host for `make conformance-live`).
// WooCommerce REST over HTTP is authenticated with OAuth 1.0a, whose signature covers
// the home URL, so the home URL follows the request: direct requests get
// http://<host>, requests proxied by AgentGate get the public HTTPS URL.
$agentgate_public   = getenv('PUBLIC_URL') ?: 'https://shop.localhost:8443';
$agentgate_internal = array_map('trim', explode(',', getenv('INTERNAL_HOSTS') ?: 'wordpress'));
$agentgate_host     = $_SERVER['HTTP_HOST'] ?? '';
if (in_array($agentgate_host, $agentgate_internal, true)) {
    define('WP_HOME', 'http://' . $agentgate_host);
    define('WP_SITEURL', 'http://' . $agentgate_host);
    define('AGENTGATE_TESTBED_INTERNAL', true);
} else {
    if (($_SERVER['HTTP_X_FORWARDED_PROTO'] ?? '') === 'https') {
        $_SERVER['HTTPS'] = 'on';
    }
    define('WP_HOME', $agentgate_public);
    define('WP_SITEURL', $agentgate_public);
}
