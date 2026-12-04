#!/bin/sh
# One-shot store setup for the test bed (wp-cli). Idempotent: safe to re-run.
set -eu
cd /var/www/html
# WooCommerce needs more than the image's 128 MB PHP memory limit under wp-cli.
wp() { php -d memory_limit=512M /usr/local/bin/wp "$@"; }
: "${PUBLIC_URL:=https://shop.localhost:8443}"

until wp db check >/dev/null 2>&1; do sleep 2; done
wp core is-installed || wp core install --url="$PUBLIC_URL" --title="AgentGate Test Shop" \
  --admin_user=admin --admin_password="$WP_ADMIN_PASSWORD" --admin_email=admin@example.com --skip-email
wp rewrite structure '/%postname%/'
wp plugin install woocommerce woocommerce-gateway-stripe --activate

wp option update woocommerce_currency USD
wp option update woocommerce_default_country US:CA
wp option update woocommerce_calc_taxes no
wp option update woocommerce_coming_soon no

# Stripe gateway in test mode, so refunds from WooCommerce (api_refund) reach Stripe.
wp option update woocommerce_stripe_settings --format=json "$(printf '{"enabled":"yes","testmode":"yes","test_publishable_key":"%s","test_secret_key":"%s"}' \
  "$STRIPE_TEST_PUBLISHABLE_KEY" "$STRIPE_TEST_SECRET_KEY")"

# Shipping zone US with a 5.00 flat rate and free shipping over 100.
wp eval '
if (!WC_Shipping_Zones::get_zones()) {
  $z = new WC_Shipping_Zone(); $z->set_zone_name("United States"); $z->add_location("US", "country"); $z->save();
  $id = $z->add_shipping_method("flat_rate");
  update_option("woocommerce_flat_rate_{$id}_settings", ["title" => "Flat rate", "cost" => "5.00", "tax_status" => "none"]);
  $id = $z->add_shipping_method("free_shipping");
  update_option("woocommerce_free_shipping_{$id}_settings", ["title" => "Free shipping", "requires" => "min_amount", "min_amount" => "100.00"]);
}'

# Products: two physical goods and one downloadable.
product() { # sku name price extra...
  sku=$1; shift
  if [ -z "$(wp wc product list --sku="$sku" --field=id --user=admin)" ]; then
    wp wc product create --user=admin --sku="$sku" "$@" >/dev/null
  fi
}
product LAMP-1 --name="Desk Lamp" --type=simple --regular_price=24.00 --manage_stock=true --stock_quantity=50 \
  --description="Adjustable LED desk lamp, warm white." --weight=1.2
product MUG-1 --name="Coffee Mug" --type=simple --regular_price=12.50 --manage_stock=true --stock_quantity=200 \
  --description="Stoneware mug, 350 ml."
product GUIDE-PDF --name="Field Guide (PDF)" --type=simple --regular_price=9.00 --virtual=true --downloadable=true \
  --description="A downloadable field guide."

# REST API key pair for AgentGate (stored the way WooCommerce stores generated keys).
wp eval '
global $wpdb;
$ck = getenv("WC_CONSUMER_KEY"); $cs = getenv("WC_CONSUMER_SECRET");
$t = $wpdb->prefix . "woocommerce_api_keys";
if (!$wpdb->get_var($wpdb->prepare("SELECT key_id FROM $t WHERE consumer_key = %s", wc_api_hash($ck)))) {
  $wpdb->insert($t, ["user_id" => 1, "description" => "AgentGate", "permissions" => "read_write",
    "consumer_key" => wc_api_hash($ck), "consumer_secret" => $cs, "truncated_key" => substr($ck, -7)]);
}'

# Order status webhooks to AgentGate (signed with WC_WEBHOOK_SECRET).
if ! wp wc webhook list --user=admin --fields=name --format=csv | grep -q "AgentGate"; then
  for topic in order.updated order.deleted; do
    wp wc webhook create --user=admin --name="AgentGate $topic" --topic="$topic" --status=active \
      --delivery_url="https://agentgate.internal/_agentgate/webhooks/woocommerce" --secret="$WC_WEBHOOK_SECRET" >/dev/null
  done
fi
echo "Store ready at $PUBLIC_URL"
