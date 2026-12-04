<?php
/**
 * Plugin Name: AgentGate test bed helpers
 * Description: Local-only glue for examples/02-woocommerce-full. Never install on a real shop.
 */

// Product permalinks fetched by AgentGate over the internal URL point at the public shop.
add_filter('woocommerce_rest_prepare_product_object', function ($response) {
    $public = getenv('PUBLIC_URL') ?: 'https://shop.localhost:8443';
    if (defined('AGENTGATE_TESTBED_INTERNAL') && isset($response->data['permalink'])) {
        $response->data['permalink'] = str_replace(untrailingslashit(home_url()), $public, $response->data['permalink']);
    }
    return $response;
}, 10, 1);

// WooCommerce delivers webhooks with wp_safe_remote_request(), which refuses private
// addresses, and verifies TLS. AgentGate's container name resolves to a private
// address and uses Caddy's internal CA, so both checks are relaxed for that host only.
add_filter('http_request_host_is_external', function ($external, $host) {
    return $host === 'agentgate.internal' ? true : $external;
}, 10, 2);
add_filter('http_request_args', function ($args, $url) {
    if (wp_parse_url($url, PHP_URL_HOST) === 'agentgate.internal') {
        $args['sslverify'] = false;
    }
    return $args;
}, 10, 2);
