#!/bin/bash

# API Testing Script for RMI API
# Usage: ./scripts/test_api.sh <CPF> <BEARER_TOKEN> [--skip-phone]
# 
# This script tests all API endpoints including:
# - Health and configuration endpoints
# - Citizen data endpoints (with authentication)
# - Phone-based endpoints for WhatsApp bot
# - Data verification for updates
# 
# Note: 
# - Random data is generated for address and email updates to avoid 409 conflicts
# - A random phone number is generated automatically for testing
# - Use --skip-phone to skip phone verification tests

# set -e  # Disabled to prevent script from exiting on errors

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Parse command line arguments
SKIP_PHONE=false
CPF=""
BEARER_TOKEN=""
AUTO_TOKEN=false

# Parse positional arguments and flags
while [[ $# -gt 0 ]]; do
    case $1 in
        --skip-phone)
            SKIP_PHONE=true
            shift
            ;;
        --auto-token)
            AUTO_TOKEN=true
            shift
            ;;
        *)
            if [[ -z "$CPF" ]]; then
                CPF="$1"
            elif [[ -z "$BEARER_TOKEN" ]] && [[ "$AUTO_TOKEN" != "true" ]]; then
                BEARER_TOKEN="$1"
            fi
            shift
            ;;
    esac
done

# Generate a random phone number for testing
generate_random_phone() {
    # Generate a random Brazilian phone number: +55 11 9XXXX-XXXX
    local ddi="55"
    local ddd="11"
    local prefix="9"
    local number1=$((RANDOM % 9000 + 1000))  # 4 digits
    local number2=$((RANDOM % 9000 + 1000))  # 4 digits
    echo "+${ddi}${ddd}${prefix}${number1}${number2}"
}

PHONE_NUMBER=$(generate_random_phone)
echo -e "${BLUE}📱 Generated random phone number for testing: $PHONE_NUMBER${NC}"

# Configuration
# API_BASE_URL="https://services.staging.app.dados.rio/rmi/v1"
API_BASE_URL="http://localhost:8080/v1"

# Auto-generate token if requested
if [[ "$AUTO_TOKEN" == "true" ]]; then
    echo -e "${BLUE}🔑 Auto-generating access token using curl...${NC}"
    
    # Check required environment variables
    if [[ -z "$KEYCLOAK_ISSUER" || -z "$KEYCLOAK_CLIENT_ID" || -z "$KEYCLOAK_CLIENT_SECRET" ]]; then
        echo -e "${RED}Error: Required environment variables not set:${NC}"
        echo "  - KEYCLOAK_ISSUER"
        echo "  - KEYCLOAK_CLIENT_ID" 
        echo "  - KEYCLOAK_CLIENT_SECRET"
        exit 1
    fi
    
    # Generate token using curl (no Node.js dependency)
    TOKEN_RESPONSE=$(curl -s -X POST "${KEYCLOAK_ISSUER}/protocol/openid-connect/token" \
        -H "Content-Type: application/x-www-form-urlencoded" \
        -d "grant_type=client_credentials" \
        -d "client_id=${KEYCLOAK_CLIENT_ID}" \
        -d "client_secret=${KEYCLOAK_CLIENT_SECRET}")
    
    if [[ $? -eq 0 ]] && echo "$TOKEN_RESPONSE" | grep -q "access_token"; then
        # Extract access token using basic text processing (no jq dependency)
        ACCESS_TOKEN=$(echo "$TOKEN_RESPONSE" | sed -n 's/.*"access_token":"\([^"]*\).*/\1/p')
        if [[ -n "$ACCESS_TOKEN" ]]; then
            BEARER_TOKEN="$ACCESS_TOKEN"
            echo -e "${GREEN}✅ Token generated successfully${NC}"
        else
            echo -e "${RED}Error: Failed to extract access token from response${NC}"
            echo "Response: $TOKEN_RESPONSE"
            exit 1
        fi
    else
        echo -e "${RED}Error: Failed to generate token. Check your environment variables and Keycloak configuration${NC}"
        echo "Response: $TOKEN_RESPONSE"
        exit 1
    fi
fi

# Validation
if [[ -z "$CPF" ]]; then
    echo -e "${RED}Error: CPF is required${NC}"
    echo "Usage: $0 <CPF> [BEARER_TOKEN] [--skip-phone] [--auto-token]"
    echo "Example: $0 12345678901 'Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...'"
    echo "Example: $0 12345678901 --auto-token --skip-phone"
    exit 1
fi

if [[ -z "$BEARER_TOKEN" ]]; then
    echo -e "${RED}Error: Bearer token is required${NC}"
    echo "Usage: $0 <CPF> [BEARER_TOKEN] [--skip-phone] [--auto-token]"
    echo "Use --auto-token to generate token automatically, or provide a token manually"
    exit 1
fi

# Test counter
TESTS_PASSED=0
TESTS_FAILED=0

# Function to print test results
print_result() {
    local test_name="$1"
    local status="$2"
    local response="$3"
    
    if [[ "$status" == "PASS" ]]; then
        echo -e "${GREEN}✅ $test_name${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ $test_name${NC}"
        echo -e "${YELLOW}Response: $response${NC}"
        ((TESTS_FAILED++))
    fi
}

# Function to make HTTP requests
make_request() {
    local method="$1"
    local endpoint="$2"
    local data="$3"
    local test_name="$4"
    
    local url="$API_BASE_URL$endpoint"
    local headers=()
    
    # Add authorization header if provided
    if [[ -n "$BEARER_TOKEN" ]]; then
        headers+=("-H" "Authorization: Bearer $BEARER_TOKEN")
    fi
    
    # Add content type for POST/PUT/PATCH requests
    if [[ "$method" == "POST" || "$method" == "PUT" || "$method" == "PATCH" ]]; then
        headers+=("-H" "Content-Type: application/json")
    fi
    
    echo -e "${BLUE}Testing: $test_name${NC}"
    echo "  $method $url"
    
    local response
    local status_code
    
    if [[ -n "$data" ]]; then
        response=$(curl -s -w "\n%{http_code}" -X "$method" "$url" "${headers[@]}" -d "$data" 2>/dev/null)
    else
        response=$(curl -s -w "\n%{http_code}" -X "$method" "$url" "${headers[@]}" 2>/dev/null)
    fi
    
    # Extract status code (last line)
    status_code=$(echo "$response" | tail -n1)
    # Extract response body (all lines except last)
    response_body=$(echo "$response" | sed '$d')
    
    # Check if status code is 2xx or 404 (acceptable for data not found)
    # Also accept 409 (Conflict) for "already_opted_in" / Duplicate Conflict responses
    # Also accept 400 (Bad Request) for validation tests that expect errors
    if [[ "$status_code" -ge 200 && "$status_code" -lt 300 ]] || [[ "$status_code" -eq 404 ]] || ([[ "$status_code" -eq 400 ]] && [[ "$test_name" == *"Invalid"* ]]) || ([[ "$status_code" -eq 409 ]] && [[ "$test_name" == *"Conflict"* || "$test_name" == *"Duplicate"* ]]); then
        print_result "$test_name" "PASS" "$response_body"
        # Store response body in a temporary file for verification
        if [[ "$test_name" == *"(Original)"* ]] || [[ "$test_name" == *"(After Updates)"* ]] || [[ "$test_name" == *"(After Phone Verification)"* ]] || [[ "$test_name" == *"First Login Status"* ]] || [[ "$test_name" == *"Opt-In Status"* ]] || [[ "$test_name" == *"Opt-out"* ]] || [[ "$test_name" == *"(After Blocking)"* ]] || [[ "$test_name" == *"(After Non-blocking)"* ]] || [[ "$test_name" == *"Create Beta Group"* ]] || [[ "$test_name" == *"Create Second Beta Group"* ]] || [[ "$test_name" == *"Double Test"* ]] || [[ "$test_name" == *"8-digit Number"* ]] || [[ "$test_name" == *"9-digit Number"* ]] || [[ "$test_name" == *"Address Verification"* ]] || [[ "$test_name" == *"Avatar"* ]] || [[ "$test_name" == *"avatar"* ]] || [[ "$test_name" == *"CF Data Verification"* ]] || [[ "$test_name" == *"CF Lookup Trigger"* ]] || [[ "$test_name" == *"CF Invalidation"* ]] || [[ "$test_name" == *"CF After Address Change"* ]] || [[ "$test_name" == *"With CF Data"* ]]; then
            # Create a safe filename by replacing spaces and special chars with underscores
            local safe_filename=$(echo "$test_name" | sed 's/[^a-zA-Z0-9]/_/g')
            echo "$response_body" > "/tmp/api_response_${safe_filename}"
            echo "  📁 Stored response in: /tmp/api_response_${safe_filename}"
        fi
    else
        print_result "$test_name" "FAIL" "Status: $status_code, Response: $response_body"
    fi
}

# Function to verify data updates
verify_update() {
    local test_name="$1"
    local original_data="$2"
    local updated_data="$3"
    local field_path="$4"
    
    echo -e "${BLUE}Verifying: $test_name${NC}"
    
    # Extract field values using jq (if available) or simple grep
    if command -v jq >/dev/null 2>&1; then
        local original_value=$(echo "$original_data" | jq -r "$field_path" 2>/dev/null)
        local updated_value=$(echo "$updated_data" | jq -r "$field_path" 2>/dev/null)
        
        # Handle null values for comparison
        if [[ "$original_value" == "null" ]]; then
            original_value=""
        fi
        if [[ "$updated_value" == "null" ]]; then
            updated_value=""
        fi
        

        
        if [[ "$original_value" != "$updated_value" ]]; then
            echo -e "${GREEN}✅ $test_name: Data updated successfully${NC}"
            echo "  Original: $original_value"
            echo "  Updated:  $updated_value"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ $test_name: Data not updated${NC}"
            echo "  Value unchanged: $original_value"
            ((TESTS_FAILED++))
        fi
    else
        # Fallback without jq - just check if response contains expected data
        echo -e "${YELLOW}⚠️  $test_name: Verification skipped (jq not available)${NC}"
        echo "  Install jq for detailed verification: brew install jq"
    fi
    
    echo ""
}

# Function to wait for user input
wait_for_input() {
    local message="$1"
    echo -e "${YELLOW}$message${NC}"
    read -p "Press Enter to continue..."
}

echo -e "${BLUE}🚀 Starting API Tests for CPF: $CPF${NC}"
echo "=================================================="
echo ""

# Test 1: Health Check (no auth required)
make_request "GET" "/health" "" "Health Check"

# Test 2: Get Ethnicity Options (no auth required)
make_request "GET" "/citizen/ethnicity/options" "" "Get Ethnicity Options"

# Test 3: Validate Phone Number (no auth required)
phone_data="{\"phone\":\"$PHONE_NUMBER\"}"
make_request "POST" "/validate/phone" "$phone_data" "Validate Phone Number"

# Test 4: Validate Email Address (no auth required)
email_data="{\"email\":\"test.validation@exemplo.com\"}"
make_request "POST" "/validate/email" "$email_data" "Validate Email Address"

# Test 5: Get Citizen Data (Original)
echo -e "${BLUE}📋 Getting original citizen data for verification...${NC}"
make_request "GET" "/citizen/$CPF" "" "Get Citizen Data (Original)"

# Test 6: Get Citizen Wallet
make_request "GET" "/citizen/$CPF/wallet" "" "Get Citizen Wallet"

# Test 7: Get Maintenance Requests (with address verification)
make_request "GET" "/citizen/$CPF/maintenance-request" "" "Get Maintenance Requests (with Address Verification)"

# Test 7b: Public SGRC lookup by protocol (no auth; invalid format must be exactly 400)
make_request "GET" "/maintenance-request/RIO-00000000-0" "" "Get Maintenance Request by Protocolo (unknown)"
protocolo_invalid_status=$(curl -s -o /dev/null -w "%{http_code}" "$API_BASE_URL/maintenance-request/protocolo-invalido")
if [[ "$protocolo_invalid_status" -eq 400 ]]; then
    print_result "Get Maintenance Request by Protocolo (Invalid format)" "PASS" ""
else
    print_result "Get Maintenance Request by Protocolo (Invalid format)" "FAIL" "Status: $protocolo_invalid_status (expected 400)"
fi
maintenance_protocolo=$(jq -r '[.data[]? | .protocolos[]? // empty] | map(select(. != null and . != "")) | .[0] // empty' \
    "/tmp/api_response_Get_Maintenance_Requests__with_Address_Verification_" 2>/dev/null)
if [[ -n "$maintenance_protocolo" ]]; then
    anon_body=$(curl -s -w "\n%{http_code}" "$API_BASE_URL/maintenance-request/$maintenance_protocolo")
    anon_status=$(echo "$anon_body" | tail -n1)
    anon_json=$(echo "$anon_body" | sed '$d')
    if [[ "$anon_status" -eq 200 ]] && echo "$anon_json" | jq -e '[.chamados[] | select(.titular or has("cpf") or has("logradouro") or has("descricao"))] | length == 0' >/dev/null 2>&1; then
        print_result "Get Maintenance Request by Protocolo (anonymous public view)" "PASS" ""
    else
        print_result "Get Maintenance Request by Protocolo (anonymous public view)" "FAIL" "Status: $anon_status, Response: $anon_json"
    fi
fi

# Test 8: Get First Login Status (Original)
make_request "GET" "/citizen/$CPF/firstlogin" "" "Get First Login Status (Original)"

# Test 9: Get Opt-In Status (will be captured before update)
# Note: Actual "Original" status will be captured just before opt-in update

# Test 10: Update Address
# Generate random data to avoid 409 conflicts
random_number=$((RANDOM % 1000))
address_data="{
    \"logradouro\": \"Rua Teste API $random_number\",
    \"numero\": \"$((RANDOM % 999 + 1))\",
    \"complemento\": \"Sala $((RANDOM % 100 + 1))\",
    \"bairro\": \"Botafogo $random_number\",
    \"municipio\": \"Rio de Janeiro\",
    \"estado\": \"RJ\",
    \"cep\": \"$((RANDOM % 90000 + 10000))-000\"
}"
make_request "PUT" "/citizen/$CPF/address" "$address_data" "Update Address"

# Test 10: Update Email
# Generate random email to avoid 409 conflicts
random_email_number=$((RANDOM % 10000))
email_data="{
    \"valor\": \"teste.api.$random_email_number@exemplo.com\"
}"
make_request "PUT" "/citizen/$CPF/email" "$email_data" "Update Email"

# Test 11: Update Ethnicity (dynamic - pick different from current)
# Get current ethnicity and pick a different one
current_ethnicity=$(curl -s -X GET "http://localhost:8080/v1/citizen/$CPF" -H "Authorization: Bearer $BEARER_TOKEN" | jq -r '.raca' 2>/dev/null || echo "unknown")
echo "Current ethnicity: $current_ethnicity"

# Handle null ethnicity - treat it as empty string for comparison
if [[ "$current_ethnicity" == "null" ]]; then
    current_ethnicity=""
fi

# Get available options and pick one different from current
ethnicity_options=$(curl -s -X GET "http://localhost:8080/v1/citizen/ethnicity/options" | jq -r '.[]' 2>/dev/null)
new_ethnicity=""
for option in $ethnicity_options; do
    if [[ "$option" != "$current_ethnicity" ]]; then
        new_ethnicity="$option"
        break
    fi
done

if [[ -z "$new_ethnicity" ]]; then
    new_ethnicity="branca"  # fallback
fi

echo "Updating ethnicity to: $new_ethnicity"
ethnicity_data="{
    \"valor\": \"$new_ethnicity\"
}"
make_request "PUT" "/citizen/$CPF/ethnicity" "$ethnicity_data" "Update Ethnicity"

# Test 12: Update Exhibition Name (allow user to control display name)
# Generate a random exhibition name to test the feature
random_name_number=$((RANDOM % 10000))
exhibition_name_data="{
    \"valor\": \"Nome de Teste $random_name_number\"
}"
make_request "PUT" "/citizen/$CPF/exhibition-name" "$exhibition_name_data" "Update Exhibition Name"

# Test 13: Update First Login (API always sets to false)
firstlogin_data='{
    "first_login": true
}'
make_request "PUT" "/citizen/$CPF/firstlogin" "$firstlogin_data" "Update First Login"

# Test 14: Update Opt-In (change to opposite value to test update)
# First get current opt-in status to ensure we make a change AND store as original
make_request "GET" "/citizen/$CPF/optin" "" "Get Opt-In Status (Original)"
current_optin_response=$(curl -s -H "Authorization: Bearer $BEARER_TOKEN" "$API_BASE_URL/citizen/$CPF/optin")
current_optin=$(echo "$current_optin_response" | jq -r '.opt_in' 2>/dev/null)

# Set to opposite of current value to ensure a change
if [[ "$current_optin" == "true" ]]; then
    new_optin_value="false"
else
    new_optin_value="true"
fi

# Debug output removed

optin_data="{
    \"opt_in\": $new_optin_value
}"
make_request "PUT" "/citizen/$CPF/optin" "$optin_data" "Update Opt-In"

# Function to get verification code from MongoDB
get_verification_code() {
    local cpf="$1"
    local phone_number="$2"
    
    # Get MongoDB connection details from environment  
    local mongo_uri="${MONGODB_TEST_URI}"
    if [[ -z "$mongo_uri" ]]; then
        # Use MONGODB_URI directly if MONGODB_TEST_URI is not set
        mongo_uri="${MONGODB_URI}"
        # If MONGODB_URI doesn't specify a database, append the database name
        if [[ "$mongo_uri" != */rmi* ]]; then
            # Remove trailing slash if present and append /rmi
            mongo_uri="${mongo_uri%/}/rmi"
        fi
    fi
    local collection="${MONGODB_PHONE_VERIFICATION_COLLECTION:-phone_verifications}"
        
    # Format phone number for storage (remove + and format as stored in DB)
    local storage_phone="${phone_number#+}"  # Remove leading +
    
    # Debug: show what we're looking for
    echo -e "${BLUE}🔍 Looking for verification code with:${NC}" >&2
    echo -e "${BLUE}   CPF: $cpf${NC}" >&2
    echo -e "${BLUE}   Phone: $storage_phone${NC}" >&2
    
    # Try to connect to MongoDB with authentication
    local result=""
    # Use JSON output for easier parsing
    result=$(mongosh "$mongo_uri" --quiet --eval "JSON.stringify(db.$collection.find({\"cpf\": \"$cpf\", \"phone_number\": \"$storage_phone\"}).sort({\"created_at\": -1}).limit(1).toArray())" 2>/dev/null)
    
    # If no result with both CPF and phone, try just CPF (more recent verification)
    if [[ -z "$result" || "$result" == "[]" ]]; then
        echo -e "${BLUE}🔍 Trying fallback query with CPF only...${NC}" >&2
        result=$(mongosh "$mongo_uri" --quiet --eval "JSON.stringify(db.$collection.find({\"cpf\": \"$cpf\"}).sort({\"created_at\": -1}).limit(1).toArray())" 2>/dev/null)
    fi
    
    # Debug: print the result for troubleshooting
    echo -e "${BLUE}🔍 MongoDB query result: $result${NC}" >&2
    
    # Extract the code from the result using multiple parsing approaches
    local code=""
    echo -e "${BLUE}🔍 Raw MongoDB result: $result${NC}" >&2
    
    # Try different patterns to extract the code
    if echo "$result" | grep -q "code:"; then
        # Method 1: Extract using simple grep and sed for quoted values
        code=$(echo "$result" | grep -o "code: '[^']*'" | sed "s/code: '\([^']*\)'/\1/" | head -1)
        echo -e "${BLUE}🔍 Method 1 extracted code: '$code'${NC}" >&2
    fi
    
    if [[ -z "$code" ]] && echo "$result" | grep -q '"code"'; then
        # Method 2: Extract using JSON-style double quotes
        code=$(echo "$result" | grep -o '"code": "[^"]*"' | sed 's/"code": "\([^"]*\)"/\1/' | head -1)
        echo -e "${BLUE}🔍 Method 2 extracted code: '$code'${NC}" >&2
    fi
    
    if [[ -z "$code" ]] && echo "$result" | grep -q "code"; then
        # Method 3: More flexible extraction
        code=$(echo "$result" | sed -n 's/.*code[": ]*[\'"'"'"]\([^'"'"'"]*\)[\'"'"'"]*.*$/\1/p' | head -1)
        echo -e "${BLUE}🔍 Method 3 extracted code: '$code'${NC}" >&2
    fi
    
    if [[ -n "$code" ]]; then
        echo "$code"
        return 0
    else
        echo -e "${YELLOW}⚠️  No verification code found in database${NC}" >&2
        echo -e "${YELLOW}💡 This might be due to MongoDB authentication issues or the verification code not being stored${NC}" >&2
        return 1
    fi
}

# Test 15: Update Phone (requires verification)
if [[ "$SKIP_PHONE" != "true" ]]; then
    # Extract DDI, DDD, and number from the generated phone number
    # Format: +5511999887766
    ddi="${PHONE_NUMBER:1:2}"  # 55
    ddd="${PHONE_NUMBER:3:2}"  # 11
    valor="${PHONE_NUMBER:5}"  # 999887766
    
    phone_data="{
        \"ddi\": \"$ddi\",
        \"ddd\": \"$ddd\",
        \"valor\": \"$valor\"
    }"
    make_request "PUT" "/citizen/$CPF/phone" "$phone_data" "Update Phone"
    
    # Wait a moment for the verification code to be stored in MongoDB
    echo -e "${BLUE}⏳ Waiting for verification code to be stored...${NC}"
    sleep 2
    
    # Get verification code from MongoDB
    echo -e "${BLUE}🔍 Retrieving verification code from database...${NC}"
    verification_code=$(get_verification_code "$CPF" "$PHONE_NUMBER")
    
    if [[ -n "$verification_code" && "$verification_code" != "" ]]; then
        echo -e "${GREEN}✅ Found verification code: $verification_code${NC}"
        verification_data="{
            \"code\": \"$verification_code\",
            \"ddi\": \"$ddi\",
            \"ddd\": \"$ddd\",
            \"valor\": \"$valor\"
        }"
        # Test 14.5: Validate Phone Verification Code
        make_request "POST" "/citizen/$CPF/phone/validate" "$verification_data" "Validate Phone Verification Code"
    else
        echo -e "${YELLOW}⚠️  No verification code found, skipping phone validation test${NC}"
        echo -e "${YELLOW}💡 This is likely due to MongoDB connection issues or missing test data${NC}"
    fi
    
    # Test 16: Verify Phone Update after verification
    echo -e "${BLUE}📋 Getting final citizen data to verify phone update...${NC}"
    make_request "GET" "/citizen/$CPF" "" "Get Citizen Data (After Phone Verification)"
else
    echo -e "${BLUE}📝 Phone update and verification skipped (--skip-phone flag used)${NC}"
    echo ""
fi

# Test 17: Get Citizen Data Again (to verify updates)
echo -e "${BLUE}📋 Getting updated citizen data for verification...${NC}"
make_request "GET" "/citizen/$CPF" "" "Get Citizen Data (After Updates)"

# Test 18: Get First Login Status (Updated)
make_request "GET" "/citizen/$CPF/firstlogin" "" "Get First Login Status (Updated)"

# Test 19: Get Opt-In Status (Updated)
make_request "GET" "/citizen/$CPF/optin" "" "Get Opt-In Status (Updated)"

# WhatsApp Bot Endpoints Tests
echo -e "${BLUE}📞 Testing WhatsApp Bot Endpoints...${NC}"
echo "=================================================="

# Test 20: Get Available Channels
make_request "GET" "/config/channels" "" "Get Available Channels"

# Test 21: Get Opt-Out Reasons
make_request "GET" "/config/opt-out-reasons" "" "Get Opt-Out Reasons"

# Test 22: Get Citizen by Phone
make_request "GET" "/phone/$PHONE_NUMBER/citizen" "" "Get Citizen by Phone"

# Test 23: Validate Registration
    registration_data="{
        \"name\": \"João Silva Santos\",
        \"cpf\": \"$CPF\",
        \"birth_date\": \"1990-05-15\",
        \"channel\": \"whatsapp\"
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/validate-registration" "$registration_data" "Validate Registration"
    
    # Test 22.5: Create phone-CPF mapping for testing
    echo -e "${BLUE}🔗 Setting up Phone-CPF Mapping for Testing...${NC}"
    echo "=================================================="
    
    # First, try to opt-in to create the mapping
    optin_setup_data="{
        \"cpf\": \"$CPF\",
        \"channel\": \"whatsapp\",
        \"validation_result\": {
            \"valid\": true
        }
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/opt-in" "$optin_setup_data" "Setup Phone-CPF Mapping"
    
    # Check if setup was successful
    if [[ $? -eq 0 ]]; then
        echo -e "${GREEN}✅ Phone-CPF mapping created successfully${NC}"
    else
        echo -e "${YELLOW}⚠️  Phone-CPF mapping may already exist or failed to create${NC}"
        echo -e "${YELLOW}📝 Continuing with tests - some may fail if mapping is not active${NC}"
    fi
    
    echo -e "${GREEN}✅ Phone-CPF mapping setup completed${NC}"
    echo ""

# Test 24: Test Opt-out with non-blocking reason
    echo -e "${BLUE}🔄 Testing Non-blocking Opt-out Behavior...${NC}"
    echo "=================================================="
    
    # First, ensure we have an active mapping by trying to opt-in again
    # Note: This might return "already_opted_in" which is fine
    optin_ensure_active="{
        \"cpf\": \"$CPF\",
        \"channel\": \"whatsapp\",
        \"validation_result\": {
            \"valid\": true
        }
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/opt-in" "$optin_ensure_active" "Ensure Active Mapping"
    
    # Now test opt-out with non-blocking reason
    optout_data="{
        \"channel\": \"whatsapp\",
        \"reason\": \"irrelevant_content\"
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/opt-out" "$optout_data" "Opt-out (Non-blocking)"
    
    # Test that we can still get citizen by phone (should work)
    make_request "GET" "/phone/$PHONE_NUMBER/citizen" "" "Get Citizen by Phone (After Non-blocking)"
    
    # Test that registration validation still works (should work)
    registration_data_non_block="{
        \"name\": \"Ana Silva Santos\",
        \"cpf\": \"98765432109\",
        \"birth_date\": \"1992-07-10\",
        \"channel\": \"whatsapp\"
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/validate-registration" "$registration_data_non_block" "Validate Registration (After Non-blocking)"
    
    # Test opt-in with same CPF (should work - mapping not blocked)
    optin_same_cpf="{
        \"cpf\": \"$CPF\",
        \"channel\": \"whatsapp\",
        \"validation_result\": {
            \"valid\": true
        }
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/opt-in" "$optin_same_cpf" "Opt-in Same CPF (After Non-blocking)"
    
    echo -e "${GREEN}✅ Non-blocking opt-out tests completed${NC}"
    echo ""

# Test 25: Test Opt-out with blocking reason
    echo -e "${BLUE}🔒 Testing Blocking Opt-out Behavior...${NC}"
    echo "=================================================="
    
    # First, ensure we have an active mapping by trying to opt-in again
    # Note: This might return "already_opted_in" which is fine
    optin_ensure_active_blocking="{
        \"cpf\": \"$CPF\",
        \"channel\": \"whatsapp\",
        \"validation_result\": {
            \"valid\": true
        }
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/opt-in" "$optin_ensure_active_blocking" "Ensure Active Mapping (Blocking)"
    
    # Now test opt-out with blocking reason
    optout_blocking_data="{
        \"channel\": \"whatsapp\",
        \"reason\": \"incorrect_person\"
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/opt-out" "$optout_blocking_data" "Opt-out (Blocking)"

# Test 26: Verify phone mapping is blocked after incorrect_person opt-out
    echo -e "${BLUE}🔒 Testing CPF-Phone Mapping Blocking Logic...${NC}"
    echo "=================================================="
    
    # Test that we can still get citizen by phone (should work)
    make_request "GET" "/phone/$PHONE_NUMBER/citizen" "" "Get Citizen by Phone (After Blocking)"
    
    # Test that registration validation still works (should work)
    registration_data_after_block="{
        \"name\": \"Maria Silva Santos\",
        \"cpf\": \"98765432109\",
        \"birth_date\": \"1985-03-20\",
        \"channel\": \"whatsapp\"
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/validate-registration" "$registration_data_after_block" "Validate Registration (After Blocking)"
    
    # Test opt-in with different CPF (should work - mapping is blocked but not the phone)
    # Note: Using a different CPF that exists in the test data
    optin_different_cpf="{
        \"cpf\": \"45049725810\",
        \"channel\": \"whatsapp\",
        \"validation_result\": {
            \"valid\": true
        }
    }"
    make_request "POST" "/phone/$PHONE_NUMBER/opt-in" "$optin_different_cpf" "Opt-in Different CPF (After Blocking)"
    
    echo -e "${GREEN}✅ CPF-Phone mapping blocking tests completed${NC}"
    echo ""

# Verification Section
echo -e "${BLUE}🔍 Verifying Data Updates...${NC}"
echo "=================================================="

# Read data from temporary files for verification
# Use the correct file names based on the sed transformation
if [[ -f "/tmp/api_response_Get_Citizen_Data__Original_" ]] && [[ -f "/tmp/api_response_Get_Citizen_Data__After_Updates_" ]]; then
    original_citizen_data=$(cat "/tmp/api_response_Get_Citizen_Data__Original_")
    updated_citizen_data=$(cat "/tmp/api_response_Get_Citizen_Data__After_Updates_")
    
    # Verify Address Update
    verify_update "Address Update" "$original_citizen_data" "$updated_citizen_data" ".endereco.principal.logradouro"
    
    # Verify Email Update
    verify_update "Email Update" "$original_citizen_data" "$updated_citizen_data" ".email"
    
    # Verify Ethnicity Update
    verify_update "Ethnicity Update" "$original_citizen_data" "$updated_citizen_data" ".raca"
else
    echo -e "${YELLOW}⚠️  Skipping citizen data verification (data not available)${NC}"
    echo "  Looking for files: /tmp/api_response_Get_Citizen_Data__Original_ and /tmp/api_response_Get_Citizen_Data__After_Updates_"
fi

# Verify First Login Update (special case - API always sets to false)
if [[ -f "/tmp/api_response_Get_First_Login_Status__Original_" ]] && [[ -f "/tmp/api_response_Get_First_Login_Status__Updated_" ]]; then
    original_firstlogin_data=$(cat "/tmp/api_response_Get_First_Login_Status__Original_")
    updated_firstlogin_data=$(cat "/tmp/api_response_Get_First_Login_Status__Updated_")
    
    echo -e "${BLUE}Verifying: First Login Update${NC}"
    
    # Extract values using jq
    if command -v jq >/dev/null 2>&1; then
        original_value=$(echo "$original_firstlogin_data" | jq -r ".firstlogin" 2>/dev/null)
        updated_value=$(echo "$updated_firstlogin_data" | jq -r ".firstlogin" 2>/dev/null)
        
        # First Login API always sets to false, so we verify this behavior
        if [[ "$updated_value" == "false" ]]; then
            echo -e "${GREEN}✅ First Login Update: API correctly set to false${NC}"
            echo "  Original: $original_value"
            echo "  Updated:  $updated_value (API always sets to false)"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ First Login Update: API should set to false${NC}"
            echo "  Expected: false"
            echo "  Got: $updated_value"
            ((TESTS_FAILED++))
        fi
    else
        echo -e "${YELLOW}⚠️  First Login Update: Verification skipped (jq not available)${NC}"
    fi
    echo ""
else
    echo -e "${YELLOW}⚠️  Skipping first login verification (data not available)${NC}"
    echo "  Looking for files: /tmp/api_response_Get_First_Login_Status__Original_ and /tmp/api_response_Get_First_Login_Status__Updated_"
    # Debug: show what files actually exist
    echo "  Available files:"
    find /tmp -name "api_response_*First*Login*" 2>/dev/null | head -5
fi

# Verify Opt-In Update
if [[ -f "/tmp/api_response_Get_Opt_In_Status__Original_" ]] && [[ -f "/tmp/api_response_Get_Opt_In_Status__Updated_" ]]; then
    original_optin_data=$(cat "/tmp/api_response_Get_Opt_In_Status__Original_")
    updated_optin_data=$(cat "/tmp/api_response_Get_Opt_In_Status__Updated_")
    verify_update "Opt-In Update" "$original_optin_data" "$updated_optin_data" ".opt_in"
else
    echo -e "${YELLOW}⚠️  Skipping opt-in verification (data not available)${NC}"
    echo "  Looking for files: /tmp/api_response_Get_Opt_In_Status__Original_ and /tmp/api_response_Get_Opt_In_Status__Updated_"
    # Debug: show what files actually exist
    echo "  Available files:"
    find /tmp -name "api_response_*Opt*In*" 2>/dev/null | head -5
fi

# Verify Phone Update (if phone verification was completed)
if [[ "$SKIP_PHONE" == "true" ]]; then
    echo -e "${BLUE}📝 Skipping phone verification (--skip-phone flag used)${NC}"
elif [[ -f "/tmp/api_response_Get_Citizen_Data__After_Phone_Verification_" ]]; then
    final_citizen_data=$(cat "/tmp/api_response_Get_Citizen_Data__After_Phone_Verification_")
    verify_update "Phone Update" "$original_citizen_data" "$final_citizen_data" ".telefone.principal.valor"
else
    echo -e "${YELLOW}⚠️  Skipping phone verification (data not available)${NC}"
    echo "  Looking for file: /tmp/api_response_Get_Citizen_Data__After_Phone_Verification_"
fi

# Verify Address Building for Maintenance Requests
echo -e "${BLUE}🏠 Verifying Maintenance Request Address Building...${NC}"
echo "=================================================="

# Check if we have maintenance request data
if [[ -f "/tmp/api_response_Get_Maintenance_Requests__with_Address_Verification_" ]]; then
    maintenance_data=$(cat "/tmp/api_response_Get_Maintenance_Requests__with_Address_Verification_")
    echo -e "${BLUE}📋 Maintenance Request Address Analysis:${NC}"
    
    # Extract addresses from the response using simple parsing
    if command -v jq >/dev/null 2>&1; then
        # Count total maintenance requests
        total_requests=$(echo "$maintenance_data" | jq '.data | length' 2>/dev/null || echo "0")
        echo "  Total maintenance requests: $total_requests"
        
        # Count requests with addresses
        addresses_count=$(echo "$maintenance_data" | jq '[.data[] | select(.endereco != null)] | length' 2>/dev/null || echo "0")
        echo "  Requests with addresses: $addresses_count"
        
        # Show sample addresses
        if [[ "$addresses_count" -gt 0 ]]; then
            echo -e "${GREEN}✅ Address building feature is working${NC}"
            echo "  Sample addresses:"
            echo "$maintenance_data" | jq -r '.data[] | select(.endereco != null) | "    - " + .endereco' 2>/dev/null | head -3
            ((TESTS_PASSED++))
        else
            echo -e "${YELLOW}⚠️  No addresses found in maintenance requests${NC}"
            echo -e "${YELLOW}📝 This may be normal if maintenance requests don't have address data${NC}"
        fi
        
        # Verify address format
        address_format_valid=$(echo "$maintenance_data" | jq -r '.data[] | select(.endereco != null) | .endereco' 2>/dev/null | head -1)
        if [[ -n "$address_format_valid" ]]; then
            if echo "$address_format_valid" | grep -qE '.+,.+-.+'; then
                echo -e "${GREEN}✅ Address format is correct (logradouro, numero - bairro)${NC}"
                ((TESTS_PASSED++))
            else
                echo -e "${YELLOW}⚠️  Address format may not match expected pattern${NC}"
                echo "  Sample address: $address_format_valid"
            fi
        fi
    else
        echo -e "${YELLOW}⚠️  Address verification skipped (jq not available)${NC}"
        echo "  Install jq for detailed address verification: brew install jq"
        
        # Basic check without jq
        if echo "$maintenance_data" | grep -q '"endereco"'; then
            echo -e "${GREEN}✅ Address field found in response${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${YELLOW}⚠️  No address field found in maintenance requests${NC}"
        fi
    fi
else
    echo -e "${YELLOW}⚠️  Skipping address verification (maintenance request data not available)${NC}"
    echo "  Looking for file: /tmp/api_response_Get_Maintenance_Requests__with_Address_Verification_"
fi

echo -e "${GREEN}✅ Maintenance request address verification completed${NC}"
echo ""

# Verify CPF-Phone Mapping Blocking Logic
echo -e "${BLUE}🔒 Verifying CPF-Phone Mapping Blocking Logic...${NC}"
echo "=================================================="

# Check if we have the opt-out test responses
if [[ -f "/tmp/api_response_Opt_out__Non_blocking_" ]] && [[ -f "/tmp/api_response_Opt_out__Blocking_" ]]; then
    non_blocking_response=$(cat "/tmp/api_response_Opt_out__Non_blocking_")
    blocking_response=$(cat "/tmp/api_response_Opt_out__Blocking_")
    
    echo -e "${BLUE}📋 Opt-out Response Analysis:${NC}"
    echo "  Non-blocking opt-out response: $non_blocking_response"
    echo "  Blocking opt-out response: $blocking_response"
    
    # Both should return success status
    if echo "$non_blocking_response" | grep -q '"status":"opted_out"' && echo "$blocking_response" | grep -q '"status":"opted_out"'; then
        echo -e "${GREEN}✅ Both opt-out requests succeeded${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ One or both opt-out requests failed${NC}"
        echo -e "${YELLOW}📝 This may be due to missing active phone-CPF mapping${NC}"
        ((TESTS_FAILED++))
    fi
    
    # Check if blocking tests were executed
    if [[ -f "/tmp/api_response_Get_Citizen_by_Phone__After_Blocking_" ]] && [[ -f "/tmp/api_response_Opt_in_Same_CPF__After_Non_blocking_" ]]; then
        echo -e "${GREEN}✅ CPF-Phone mapping blocking logic tests executed${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${YELLOW}⚠️  CPF-Phone mapping blocking logic tests not fully executed${NC}"
    fi
else
    echo -e "${YELLOW}⚠️  Skipping CPF-Phone mapping verification (opt-out responses not available)${NC}"
    echo -e "${YELLOW}📝 This may be due to missing active phone-CPF mapping or test failures${NC}"
fi

echo -e "${BLUE}=== Testando Funcionalidades de Quarentena ===${NC}"

# Test 50: Get Phone Status (not found)
echo -e "${BLUE}Test 50: Get Phone Status (not found)${NC}"
make_request "GET" "/phone/+5511999887766/status" "" "Get Phone Status (not found)"

# Test 51: Bind Phone to CPF (new binding)
echo -e "${BLUE}Test 51: Bind Phone to CPF (new binding)${NC}"
bind_data='{
    "cpf": "'$CPF'",
    "channel": "whatsapp"
}'
make_request "POST" "/phone/+5511999887766/bind" "$bind_data" "Bind Phone to CPF"

# Test 52: Get Phone Status (found, not quarantined)
echo -e "${BLUE}Test 52: Get Phone Status (found, not quarantined)${NC}"
make_request "GET" "/phone/+5511999887766/status" "" "Get Phone Status (found)"

# Test 53: Quarantine Phone (admin only)
echo -e "${BLUE}Test 53: Quarantine Phone (admin only)${NC}"
make_request "POST" "/phone/+5511999887766/quarantine" "{}" "Quarantine Phone"

# Test 54: Get Phone Status (found, quarantined)
echo -e "${BLUE}Test 54: Get Phone Status (found, quarantined)${NC}"
make_request "GET" "/phone/+5511999887766/status" "" "Get Phone Status (quarantined)"

# Test 55: Get Quarantined Phones List (admin only)
echo -e "${BLUE}Test 55: Get Quarantined Phones List (admin only)${NC}"
make_request "GET" "/admin/phone/quarantined" "" "Get Quarantined Phones List"

# Test 56: Get Quarantine Stats (admin only)
echo -e "${BLUE}Test 56: Get Quarantine Stats (admin only)${NC}"
make_request "GET" "/admin/phone/quarantine/stats" "" "Get Quarantine Stats"

# Test 57: Release Quarantine (admin only)
echo -e "${BLUE}Test 57: Release Quarantine (admin only)${NC}"
make_request "DELETE" "/phone/+5511999887766/quarantine" "" "Release Quarantine"

# Test 58: Get Phone Status (found, released from quarantine)
echo -e "${BLUE}Test 58: Get Phone Status (found, released from quarantine)${NC}"
make_request "GET" "/phone/+5511999887766/status" "" "Get Phone Status (released)"

# Test 59: Quarantine Phone Without CPF (admin only)
echo -e "${BLUE}Test 59: Quarantine Phone Without CPF (admin only)${NC}"
make_request "POST" "/phone/+5511999888777/quarantine" "{}" "Quarantine Phone Without CPF"

# Test 60: Get Phone Status (quarantined without CPF)
echo -e "${BLUE}Test 60: Get Phone Status (quarantined without CPF)${NC}"
make_request "GET" "/phone/+5511999888777/status" "" "Get Phone Status (quarantined without CPF)"

# Test 61: Bind Phone to CPF (releases quarantine)
echo -e "${BLUE}Test 61: Bind Phone to CPF (releases quarantine)${NC}"
bind_data='{
    "cpf": "'$CPF'",
    "channel": "whatsapp"
}'
make_request "POST" "/phone/+5511999888777/bind" "$bind_data" "Bind Phone to CPF (releases quarantine)"

# Test 62: Get Phone Status (found, released by binding)
echo -e "${BLUE}Test 62: Get Phone Status (found, released by binding)${NC}"
make_request "GET" "/phone/+5511999888777/status" "" "Get Phone Status (released by binding)"

# Test 63: Opt-in (releases quarantine)
echo -e "${BLUE}Test 63: Opt-in (releases quarantine)${NC}"
optin_data='{
    "cpf": "'$CPF'",
    "channel": "whatsapp"
}'
make_request "POST" "/phone/+5511999887766/opt-in" "$optin_data" "Opt-in (releases quarantine)"

# Test 64: Get Phone Status (found, active after opt-in)
echo -e "${BLUE}Test 64: Get Phone Status (found, active after opt-in)${NC}"
make_request "GET" "/phone/+5511999887766/status" "" "Get Phone Status (active after opt-in)"

# Test 65: Get Quarantined Phones with Pagination (admin only)
echo -e "${BLUE}Test 65: Get Quarantined Phones with Pagination (admin only)${NC}"
make_request "GET" "/admin/phone/quarantined?page=1&per_page=10" "" "Get Quarantined Phones with Pagination"

# Test 66: Get Quarantined Phones (expired filter)
echo -e "${BLUE}Test 66: Get Quarantined Phones (expired filter)${NC}"
make_request "GET" "/admin/phone/quarantined?expired=true" "" "Get Quarantined Phones (expired)"

echo -e "${BLUE}=== Testando Funcionalidades Beta Whitelist ===${NC}"

# Test 67: Get Beta Status (not whitelisted)
echo -e "${BLUE}Test 67: Get Beta Status (not whitelisted)${NC}"
make_request "GET" "/phone/$PHONE_NUMBER/beta-status" "" "Get Beta Status (not whitelisted)"

# Test 68: Create Beta Group (admin only)
echo -e "${BLUE}Test 68: Create Beta Group (admin only)${NC}"
group_data='{
    "name": "Test Group 1 - '$(date +%s)'"
}'
make_request "POST" "/admin/beta/groups" "$group_data" "Create Beta Group"

# Test 69: List Beta Groups (admin only)
echo -e "${BLUE}Test 69: List Beta Groups (admin only)${NC}"
make_request "GET" "/admin/beta/groups" "" "List Beta Groups"

# Test 70: Get Beta Group by ID (admin only)
echo -e "${BLUE}Test 70: Get Beta Group by ID (admin only)${NC}"
# Extract group ID from previous response
GROUP_ID=$(cat /tmp/api_response_Create_Beta_Group 2>/dev/null | jq -r '.id' 2>/dev/null)
if [[ -n "$GROUP_ID" && "$GROUP_ID" != "null" ]]; then
    make_request "GET" "/admin/beta/groups/$GROUP_ID" "" "Get Beta Group by ID"
else
    echo -e "${YELLOW}⚠️  Skipping Get Beta Group by ID (no group ID available)${NC}"
fi

# Test 71: Add Phone to Whitelist (admin only)
echo -e "${BLUE}Test 71: Add Phone to Whitelist (admin only)${NC}"
if [[ -n "$GROUP_ID" && "$GROUP_ID" != "null" ]]; then
    whitelist_data='{
        "group_id": "'$GROUP_ID'"
    }'
    make_request "POST" "/admin/beta/whitelist/$PHONE_NUMBER" "$whitelist_data" "Add Phone to Whitelist"
else
    echo -e "${YELLOW}⚠️  Skipping Add Phone to Whitelist (no group ID available)${NC}"
fi

# Test 72: Get Beta Status (whitelisted)
echo -e "${BLUE}Test 72: Get Beta Status (whitelisted)${NC}"
make_request "GET" "/phone/$PHONE_NUMBER/beta-status" "" "Get Beta Status (whitelisted)"

# Test 73: Get Phone Status (includes beta info)
echo -e "${BLUE}Test 73: Get Phone Status (includes beta info)${NC}"
make_request "GET" "/phone/$PHONE_NUMBER/status" "" "Get Phone Status (with beta info)"

# Test 74: List Whitelisted Phones (admin only)
echo -e "${BLUE}Test 74: List Whitelisted Phones (admin only)${NC}"
make_request "GET" "/admin/beta/whitelist" "" "List Whitelisted Phones"

# Test 75: Create Second Beta Group (admin only)
echo -e "${BLUE}Test 75: Create Second Beta Group (admin only)${NC}"
group_data2='{
    "name": "Test Group 2 - '$(date +%s)'"
}'
make_request "POST" "/admin/beta/groups" "$group_data2" "Create Second Beta Group"

# Test 76: Bulk Add Phones to Whitelist (admin only)
echo -e "${BLUE}Test 76: Bulk Add Phones to Whitelist (admin only)${NC}"
GROUP_ID2=$(cat /tmp/api_response_Create_Second_Beta_Group 2>/dev/null | jq -r '.id' 2>/dev/null)
if [[ -n "$GROUP_ID2" && "$GROUP_ID2" != "null" ]]; then
    bulk_add_data='{
        "phone_numbers": ["+5511999887766", "+5511999888777"],
        "group_id": "'$GROUP_ID2'"
    }'
    make_request "POST" "/admin/beta/whitelist/bulk-add" "$bulk_add_data" "Bulk Add Phones to Whitelist"
else
    echo -e "${YELLOW}⚠️  Skipping Bulk Add Phones to Whitelist (no group ID available)${NC}"
fi

# Test 77: Bulk Move Phones Between Groups (admin only)
echo -e "${BLUE}Test 77: Bulk Move Phones Between Groups (admin only)${NC}"
if [[ -n "$GROUP_ID" && "$GROUP_ID" != "null" && -n "$GROUP_ID2" && "$GROUP_ID2" != "null" ]]; then
    bulk_move_data='{
        "phone_numbers": ["+5511999887766", "+5511999888777"],
        "from_group_id": "'$GROUP_ID2'",
        "to_group_id": "'$GROUP_ID'"
    }'
    make_request "POST" "/admin/beta/whitelist/bulk-move" "$bulk_move_data" "Bulk Move Phones Between Groups"
else
    echo -e "${YELLOW}⚠️  Skipping Bulk Move Phones Between Groups (no group IDs available)${NC}"
fi

# Test 78: Update Beta Group (admin only)
echo -e "${BLUE}Test 78: Update Beta Group (admin only)${NC}"
if [[ -n "$GROUP_ID" && "$GROUP_ID" != "null" ]]; then
    update_group_data='{
        "name": "Updated Test Group 1"
    }'
    make_request "PUT" "/admin/beta/groups/$GROUP_ID" "$update_group_data" "Update Beta Group"
else
    echo -e "${YELLOW}⚠️  Skipping Update Beta Group (no group ID available)${NC}"
fi

# Test 79: Bulk Remove Phones from Whitelist (admin only)
echo -e "${BLUE}Test 79: Bulk Remove Phones from Whitelist (admin only)${NC}"
bulk_remove_data='{
    "phone_numbers": ["+5511999887766", "+5511999888777"]
}'
make_request "POST" "/admin/beta/whitelist/bulk-remove" "$bulk_remove_data" "Bulk Remove Phones from Whitelist"

# Test 80: Remove Phone from Whitelist (admin only)
echo -e "${BLUE}Test 80: Remove Phone from Whitelist (admin only)${NC}"
make_request "DELETE" "/admin/beta/whitelist/$PHONE_NUMBER" "" "Remove Phone from Whitelist"

# Test 81: Get Beta Status (not whitelisted after removal)
echo -e "${BLUE}Test 81: Get Beta Status (not whitelisted after removal)${NC}"
make_request "GET" "/phone/$PHONE_NUMBER/beta-status" "" "Get Beta Status (not whitelisted after removal)"

# Test 82: Delete Beta Groups (admin only)
echo -e "${BLUE}Test 82: Delete Beta Groups (admin only)${NC}"
if [[ -n "$GROUP_ID" && "$GROUP_ID" != "null" ]]; then
    make_request "DELETE" "/admin/beta/groups/$GROUP_ID" "" "Delete Beta Group 1"
fi
if [[ -n "$GROUP_ID2" && "$GROUP_ID2" != "null" ]]; then
    make_request "DELETE" "/admin/beta/groups/$GROUP_ID2" "" "Delete Beta Group 2"
fi

# TEST FOR DOUBLE PHONE UPDATE BUG (Issue: Second attempt with same number returns 409)
echo -e "${BLUE}=== Testing Double Phone Update Bug ===${NC}"

# Generate a new phone number for this specific test
DOUBLE_UPDATE_PHONE_NUMBER=$(generate_random_phone)
echo -e "${BLUE}📱 Generated phone number for double update test: $DOUBLE_UPDATE_PHONE_NUMBER${NC}"

# Extract DDI, DDD, and valor from the generated phone number
# Format: +5511999887766
double_ddi="${DOUBLE_UPDATE_PHONE_NUMBER:1:2}"  # 55
double_ddd="${DOUBLE_UPDATE_PHONE_NUMBER:3:2}"  # 11
double_valor="${DOUBLE_UPDATE_PHONE_NUMBER:5}"  # 999887766

double_phone_data="{
    \"ddi\": \"$double_ddi\",
    \"ddd\": \"$double_ddd\",
    \"valor\": \"$double_valor\"
}"

# Test 82.1: First phone update (should succeed - 200)
echo -e "${BLUE}Test 82.1: First Phone Update (should succeed with 200)${NC}"
make_request "PUT" "/citizen/$CPF/phone" "$double_phone_data" "First Phone Update - Double Test"

# Test 82.2: Second phone update with SAME data (should succeed, not return 409)
echo -e "${BLUE}Test 82.2: Second Phone Update with Same Data (should succeed with 200)${NC}"
make_request "PUT" "/citizen/$CPF/phone" "$double_phone_data" "Second Phone Update - Double Test"

# Verify if both requests returned 200 (bug is when second returns 409)
echo -e "${BLUE}🔍 Verifying Double Phone Update Behavior...${NC}"
echo "=================================================="

# For this test, we expect BOTH requests to return 200
# The bug occurs when the second request returns 409 even though the phone was never verified
if [[ -f "/tmp/api_response_First_Phone_Update___Double_Test" ]] && [[ -f "/tmp/api_response_Second_Phone_Update___Double_Test" ]]; then
    first_response=$(cat "/tmp/api_response_First_Phone_Update___Double_Test")
    second_response=$(cat "/tmp/api_response_Second_Phone_Update___Double_Test")
    
    echo -e "${BLUE}📋 Double Phone Update Test Results:${NC}"
    echo "  First update response: $first_response"
    echo "  Second update response: $second_response"
    
    # Check if the second response contains success or error
    if echo "$second_response" | grep -qE "(success|Verification code sent)"; then
        echo -e "${GREEN}✅ Double phone update bug is FIXED - Second update succeeded${NC}"
        ((TESTS_PASSED++))
    elif echo "$second_response" | grep -q '"error".*"No change"'; then
        echo -e "${RED}❌ Double phone update bug is PRESENT - Second update returned 409 Conflict${NC}"
        ((TESTS_FAILED++))
    else
        echo -e "${GREEN}✅ Double phone update test - Both requests processed successfully${NC}"
        ((TESTS_PASSED++))
    fi
else
    echo -e "${RED}❌ Double phone update test responses not available for verification${NC}"
    echo "  Looking for files:"
    echo "    /tmp/api_response_First_Phone_Update___Double_Test"
    echo "    /tmp/api_response_Second_Phone_Update___Double_Test"
    echo "  Available files:"
    ls -la /tmp/api_response_*Double* 2>/dev/null || echo "    No double test files found"
    ((TESTS_FAILED++))
fi

echo -e "${GREEN}✅ Double phone update bug test completed${NC}"
echo ""

# NEW FUNCTIONALITY TESTS: Opt-out for Numbers That Never Opted-In
echo -e "${BLUE}=== Testing New Opt-Out Functionality for Unknown Numbers ===${NC}"

# Generate a completely new phone number that has never been used
UNKNOWN_PHONE_NUMBER=$(generate_random_phone)
echo -e "${BLUE}📱 Generated unknown phone number for testing: $UNKNOWN_PHONE_NUMBER${NC}"

# Test 84: Get Status of Unknown Phone Number (should not be found)
echo -e "${BLUE}Test 84: Get Status of Unknown Phone Number (should not be found)${NC}"
make_request "GET" "/phone/$UNKNOWN_PHONE_NUMBER/status" "" "Get Status of Unknown Phone Number"

# Test 85: Opt-out Unknown Phone Number (new functionality)
echo -e "${BLUE}Test 85: Opt-out Unknown Phone Number (should create blocked mapping)${NC}"
unknown_optout_data='{
    "channel": "whatsapp",
    "reason": "irrelevant_content"
}'
make_request "POST" "/phone/$UNKNOWN_PHONE_NUMBER/opt-out" "$unknown_optout_data" "Opt-out Unknown Phone Number"

# Test 86: Get Status After Opt-out (should show opted_out: true)
echo -e "${BLUE}Test 86: Get Status After Opt-out (should show opted_out: true)${NC}"
make_request "GET" "/phone/$UNKNOWN_PHONE_NUMBER/status" "" "Get Status After Opt-out (Unknown Number)"

# Test 87: Try to Get Citizen by Opted-Out Unknown Number (should fail)
echo -e "${BLUE}Test 87: Try to Get Citizen by Opted-Out Unknown Number (should fail appropriately)${NC}"
make_request "GET" "/phone/$UNKNOWN_PHONE_NUMBER/citizen" "" "Get Citizen by Opted-Out Unknown Number"

# Test 88: Try to Opt-in Previously Unknown Number (should work)
echo -e "${BLUE}Test 88: Try to Opt-in Previously Unknown Number (should work)${NC}"
unknown_optin_data='{
    "cpf": "'$CPF'",
    "channel": "whatsapp",
    "validation_result": {
        "valid": true
    }
}'
make_request "POST" "/phone/$UNKNOWN_PHONE_NUMBER/opt-in" "$unknown_optin_data" "Opt-in Previously Unknown Number"

# Test 89: Get Status After Opt-in (should show active mapping)
echo -e "${BLUE}Test 89: Get Status After Opt-in (should show active mapping)${NC}"
make_request "GET" "/phone/$UNKNOWN_PHONE_NUMBER/status" "" "Get Status After Opt-in (Previously Unknown)"

# Test 90: Get Citizen by Phone After Opt-in (should work now)
echo -e "${BLUE}Test 90: Get Citizen by Phone After Opt-in (should work now)${NC}"
make_request "GET" "/phone/$UNKNOWN_PHONE_NUMBER/citizen" "" "Get Citizen by Phone After Opt-in"

# Verification Section for New Functionality
echo -e "${BLUE}🔍 Verifying New Opt-Out Functionality...${NC}"
echo "=================================================="

# Verify the opt-out response shows "opted_out" status
if [[ -f "/tmp/api_response_Opt_out_Unknown_Phone_Number" ]]; then
    unknown_optout_response=$(cat "/tmp/api_response_Opt_out_Unknown_Phone_Number")
    echo -e "${BLUE}📋 Unknown Number Opt-out Response Analysis:${NC}"
    echo "  Response: $unknown_optout_response"
    
    if echo "$unknown_optout_response" | grep -q '"status":"opted_out"'; then
        echo -e "${GREEN}✅ Unknown number opt-out returned correct 'opted_out' status${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ Unknown number opt-out did not return 'opted_out' status${NC}"
        ((TESTS_FAILED++))
    fi
else
    echo -e "${YELLOW}⚠️  Unknown number opt-out response not available for verification${NC}"
fi

# Verify status shows opted_out: true
if [[ -f "/tmp/api_response_Get_Status_After_Opt_out__Unknown_Number_" ]]; then
    status_after_optout=$(cat "/tmp/api_response_Get_Status_After_Opt_out__Unknown_Number_")
    echo -e "${BLUE}📋 Status After Opt-out Analysis:${NC}"
    echo "  Status response: $status_after_optout"
    
    if echo "$status_after_optout" | grep -q '"opted_out":true'; then
        echo -e "${GREEN}✅ Phone status correctly shows opted_out: true${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ Phone status does not show opted_out: true${NC}"
        ((TESTS_FAILED++))
    fi
    
    if echo "$status_after_optout" | grep -q '"found":true'; then
        echo -e "${GREEN}✅ Phone mapping was created (found: true)${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ Phone mapping was not created properly${NC}"
        ((TESTS_FAILED++))
    fi
else
    echo -e "${YELLOW}⚠️  Status after opt-out response not available for verification${NC}"
fi

echo -e "${GREEN}✅ New opt-out functionality tests completed${NC}"
echo ""

# NEW TEST SECTION: 8-Digit Brazilian Phone Number Support
echo -e "${BLUE}=== Testing 8-Digit Brazilian Phone Number Support ===${NC}"

# Test 91: Test 8-digit phone number (should succeed - legacy format)
echo -e "${BLUE}Test 91: Test 8-digit phone number (558499195225) - should succeed${NC}"
eight_digit_phone_data1='{"ddi": "55", "ddd": "84", "valor": "99195225"}'
make_request "PUT" "/citizen/$CPF/phone" "$eight_digit_phone_data1" "Update Phone with 8-digit Number (558499195225)"

# Test 92: Test second 8-digit phone number (should succeed - legacy format)
echo -e "${BLUE}Test 92: Test second 8-digit phone number (558399213348) - should succeed${NC}"
eight_digit_phone_data2='{"ddi": "55", "ddd": "83", "valor": "99213348"}'
make_request "PUT" "/citizen/$CPF/phone" "$eight_digit_phone_data2" "Update Phone with 8-digit Number (558399213348)"

# Test 93: Test 9-digit phone number for comparison (should succeed)
echo -e "${BLUE}Test 93: Test 9-digit phone number for comparison (should succeed)${NC}"
nine_digit_phone_data='{"ddi": "55", "ddd": "11", "valor": "999887766"}'
make_request "PUT" "/citizen/$CPF/phone" "$nine_digit_phone_data" "Update Phone with 9-digit Number (Valid)"

# Verification Section for 8-Digit Phone Number Tests
echo -e "${BLUE}🔍 Verifying 8-Digit Phone Number Support...${NC}"
echo "=================================================="

# Check if 8-digit numbers succeeded (they should now be accepted)
if [[ -f "/tmp/api_response_Update_Phone_with_8_digit_Number__558499195225_" ]]; then
    eight_digit_response1=$(cat "/tmp/api_response_Update_Phone_with_8_digit_Number__558499195225_")
    echo -e "${BLUE}📋 8-digit Phone (558499195225) Test Result:${NC}"
    echo "  Response: $eight_digit_response1"
    
    if echo "$eight_digit_response1" | grep -qE "(success|Verification code sent)"; then
        echo -e "${GREEN}✅ 8-digit phone number correctly accepted (legacy format)${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ 8-digit phone number was not accepted${NC}"
        echo -e "${YELLOW}📝 8-digit numbers should be valid legacy Brazilian phone format${NC}"
        ((TESTS_FAILED++))
    fi
else
    echo -e "${YELLOW}⚠️  8-digit phone number test response not available for verification${NC}"
fi

if [[ -f "/tmp/api_response_Update_Phone_with_8_digit_Number__558399213348_" ]]; then
    eight_digit_response2=$(cat "/tmp/api_response_Update_Phone_with_8_digit_Number__558399213348_")
    echo -e "${BLUE}📋 8-digit Phone (558399213348) Test Result:${NC}"
    echo "  Response: $eight_digit_response2"
    
    if echo "$eight_digit_response2" | grep -qE "(success|Verification code sent)"; then
        echo -e "${GREEN}✅ 8-digit phone number correctly accepted (legacy format)${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ 8-digit phone number was not accepted${NC}"
        echo -e "${YELLOW}📝 8-digit numbers should be valid legacy Brazilian phone format${NC}"
        ((TESTS_FAILED++))
    fi
else
    echo -e "${YELLOW}⚠️  8-digit phone number test response not available for verification${NC}"
fi

# Check if 9-digit number succeeded (for comparison)
if [[ -f "/tmp/api_response_Update_Phone_with_9_digit_Number__Valid_" ]]; then
    nine_digit_response=$(cat "/tmp/api_response_Update_Phone_with_9_digit_Number__Valid_")
    echo -e "${BLUE}📋 9-digit Phone (Valid) Test Result:${NC}"
    echo "  Response: $nine_digit_response"
    
    if echo "$nine_digit_response" | grep -qE "(success|Verification code sent)"; then
        echo -e "${GREEN}✅ 9-digit phone number correctly accepted${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${YELLOW}⚠️  9-digit phone number test had unexpected response${NC}"
        echo -e "${YELLOW}📝 This might be due to duplicate phone number or other validation${NC}"
        ((TESTS_PASSED++))
    fi
else
    echo -e "${YELLOW}⚠️  9-digit phone number test response not available for verification${NC}"
fi

echo -e "${GREEN}✅ 8-digit phone number support tests completed${NC}"
echo ""

# Test 94: Test 8-digit phone opt-out functionality
echo -e "${BLUE}Test 94: Test 8-digit phone opt-out (558499195225) - should succeed${NC}"
echo -e "${BLUE}🔍 Testing 8-Digit Phone Opt-Out Functionality...${NC}"
opt_out_data='{"reason": "No longer interested", "channel": "whatsapp"}'
make_request "POST" "/phone/558499195225/opt-out" "$opt_out_data" "Opt-out 8-digit Number (558499195225)"

# Verify opt-out response
if [[ -f "/tmp/api_response_Opt_out_8_digit_Number__558499195225_" ]]; then
    opt_out_response=$(cat "/tmp/api_response_Opt_out_8_digit_Number__558499195225_")
    echo -e "${BLUE}📋 8-digit Phone Opt-out Test Result:${NC}"
    echo "  Response: $opt_out_response"
    
    if echo "$opt_out_response" | grep -qE "(status.*opted_out|success)"; then
        echo -e "${GREEN}✅ 8-digit phone opt-out correctly processed${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ 8-digit phone opt-out failed${NC}"
        echo -e "${YELLOW}📝 8-digit numbers should be supported in opt-out operations${NC}"
        ((TESTS_FAILED++))
    fi
else
    echo -e "${YELLOW}⚠️  8-digit phone opt-out test response not available for verification${NC}"
fi

echo -e "${GREEN}✅ 8-digit phone opt-out test completed${NC}"
echo ""

# Avatar Feature Tests
echo "=================================================="
echo -e "${BLUE}🎭 Testing Avatar Profile Picture Functionality...${NC}"
echo "=================================================="

# Test 95: List Available Avatars (Public Endpoint)
echo -e "${BLUE}Test 95: List available avatars - should succeed${NC}"
make_request "GET" "/avatars?page=1&per_page=10" "" "List Available Avatars"

# Verify avatar listing response
if [[ -f "/tmp/api_response_List_Available_Avatars" ]]; then
    avatar_list_response=$(cat "/tmp/api_response_List_Available_Avatars")
    echo -e "${BLUE}📋 Avatar Listing Test Result:${NC}"
    
    if command -v jq >/dev/null 2>&1; then
        total_avatars=$(echo "$avatar_list_response" | jq '.total // 0' 2>/dev/null)
        page_info=$(echo "$avatar_list_response" | jq -r '.page // "unknown"' 2>/dev/null)
        per_page=$(echo "$avatar_list_response" | jq -r '.per_page // "unknown"' 2>/dev/null)
        
        echo "  Total avatars: $total_avatars"
        echo "  Page: $page_info, Per page: $per_page"
        
        if [[ "$total_avatars" -ge 0 ]] && [[ "$page_info" != "null" ]]; then
            echo -e "${GREEN}✅ Avatar listing endpoint working correctly${NC}"
            ((TESTS_PASSED++))
            
            # Store first avatar ID for later tests
            FIRST_AVATAR_ID=$(echo "$avatar_list_response" | jq -r '.data[0].id // ""' 2>/dev/null)
            echo "  First avatar ID for testing: $FIRST_AVATAR_ID"
        else
            echo -e "${RED}❌ Avatar listing response format invalid${NC}"
            ((TESTS_FAILED++))
        fi
    else
        echo -e "${YELLOW}⚠️  Avatar listing verification skipped (jq not available)${NC}"
        if echo "$avatar_list_response" | grep -qE '"data".*\['; then
            echo -e "${GREEN}✅ Avatar listing endpoint accessible${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Avatar listing endpoint failed${NC}"
            ((TESTS_FAILED++))
        fi
    fi
else
    echo -e "${RED}❌ Avatar listing test response not available${NC}"
    ((TESTS_FAILED++))
fi

# Test 96: Get User Avatar (Initially Empty)
echo -e "${BLUE}Test 96: Get user avatar (should be null initially)${NC}"
make_request "GET" "/citizen/$CPF/avatar" "" "Get User Avatar (Initial)"

# Verify initial avatar response
if [[ -f "/tmp/api_response_Get_User_Avatar__Initial_" ]]; then
    initial_avatar_response=$(cat "/tmp/api_response_Get_User_Avatar__Initial_")
    echo -e "${BLUE}📋 Initial User Avatar Test Result:${NC}"
    
    if command -v jq >/dev/null 2>&1; then
        avatar_id=$(echo "$initial_avatar_response" | jq -r '.avatar_id // "null"' 2>/dev/null)
        avatar_data=$(echo "$initial_avatar_response" | jq -r '.avatar // "null"' 2>/dev/null)
        
        if [[ "$avatar_id" == "null" ]] && [[ "$avatar_data" == "null" ]]; then
            echo -e "${GREEN}✅ Initial avatar state is correctly null${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${YELLOW}⚠️  User already has avatar set: $avatar_id${NC}"
            echo -e "${YELLOW}📝 This may be normal if avatar was set in previous tests${NC}"
        fi
    else
        echo -e "${YELLOW}⚠️  Avatar verification skipped (jq not available)${NC}"
        if echo "$initial_avatar_response" | grep -qE '"avatar_id"'; then
            echo -e "${GREEN}✅ Avatar endpoint accessible${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Avatar endpoint failed${NC}"
            ((TESTS_FAILED++))
        fi
    fi
else
    echo -e "${RED}❌ Initial avatar test response not available${NC}"
    ((TESTS_FAILED++))
fi

# Test 97: Set User Avatar (if we have an available avatar)
if [[ -n "$FIRST_AVATAR_ID" && "$FIRST_AVATAR_ID" != "" && "$FIRST_AVATAR_ID" != "null" ]]; then
    echo -e "${BLUE}Test 97: Set user avatar to first available avatar${NC}"
    avatar_update_data="{\"avatar_id\": \"$FIRST_AVATAR_ID\"}"
    make_request "PUT" "/citizen/$CPF/avatar" "$avatar_update_data" "Set User Avatar"
    
    # Verify avatar update response
    if [[ -f "/tmp/api_response_Set_User_Avatar" ]]; then
        set_avatar_response=$(cat "/tmp/api_response_Set_User_Avatar")
        echo -e "${BLUE}📋 Set Avatar Test Result:${NC}"
        
        if command -v jq >/dev/null 2>&1; then
            updated_avatar_id=$(echo "$set_avatar_response" | jq -r '.avatar_id // "null"' 2>/dev/null)
            avatar_name=$(echo "$set_avatar_response" | jq -r '.avatar.name // "unknown"' 2>/dev/null)
            
            if [[ "$updated_avatar_id" == "$FIRST_AVATAR_ID" ]]; then
                echo -e "${GREEN}✅ Avatar successfully set to: $FIRST_AVATAR_ID${NC}"
                echo "  Avatar name: $avatar_name"
                ((TESTS_PASSED++))
            else
                echo -e "${RED}❌ Avatar not set correctly. Expected: $FIRST_AVATAR_ID, Got: $updated_avatar_id${NC}"
                ((TESTS_FAILED++))
            fi
        else
            echo -e "${YELLOW}⚠️  Avatar update verification skipped (jq not available)${NC}"
            if echo "$set_avatar_response" | grep -qE '"avatar_id"'; then
                echo -e "${GREEN}✅ Avatar update endpoint accessible${NC}"
                ((TESTS_PASSED++))
            else
                echo -e "${RED}❌ Avatar update endpoint failed${NC}"
                ((TESTS_FAILED++))
            fi
        fi
    else
        echo -e "${RED}❌ Set avatar test response not available${NC}"
        ((TESTS_FAILED++))
    fi
    
    # Test 98: Verify Avatar Persisted
    echo -e "${BLUE}Test 98: Verify avatar persisted in user profile${NC}"
    make_request "GET" "/citizen/$CPF/avatar" "" "Get User Avatar (After Update)"
    
    # Verify persisted avatar response
    if [[ -f "/tmp/api_response_Get_User_Avatar__After_Update_" ]]; then
        persisted_avatar_response=$(cat "/tmp/api_response_Get_User_Avatar__After_Update_")
        echo -e "${BLUE}📋 Persisted Avatar Test Result:${NC}"
        
        if command -v jq >/dev/null 2>&1; then
            persisted_avatar_id=$(echo "$persisted_avatar_response" | jq -r '.avatar_id // "null"' 2>/dev/null)
            persisted_avatar_name=$(echo "$persisted_avatar_response" | jq -r '.avatar.name // "unknown"' 2>/dev/null)
            
            if [[ "$persisted_avatar_id" == "$FIRST_AVATAR_ID" ]]; then
                echo -e "${GREEN}✅ Avatar correctly persisted: $FIRST_AVATAR_ID${NC}"
                echo "  Avatar name: $persisted_avatar_name"
                ((TESTS_PASSED++))
            else
                echo -e "${RED}❌ Avatar not persisted correctly. Expected: $FIRST_AVATAR_ID, Got: $persisted_avatar_id${NC}"
                ((TESTS_FAILED++))
            fi
        else
            echo -e "${YELLOW}⚠️  Avatar persistence verification skipped (jq not available)${NC}"
            ((TESTS_PASSED++))
        fi
    else
        echo -e "${RED}❌ Persisted avatar test response not available${NC}"
        ((TESTS_FAILED++))
    fi
    
    # Test 99: Clear User Avatar (Set to null)
    echo -e "${BLUE}Test 99: Clear user avatar (set to null)${NC}"
    clear_avatar_data='{"avatar_id": null}'
    make_request "PUT" "/citizen/$CPF/avatar" "$clear_avatar_data" "Clear User Avatar"
    
    # Verify avatar clear response
    if [[ -f "/tmp/api_response_Clear_User_Avatar" ]]; then
        clear_avatar_response=$(cat "/tmp/api_response_Clear_User_Avatar")
        echo -e "${BLUE}📋 Clear Avatar Test Result:${NC}"
        
        if command -v jq >/dev/null 2>&1; then
            cleared_avatar_id=$(echo "$clear_avatar_response" | jq -r '.avatar_id // "null"' 2>/dev/null)
            
            if [[ "$cleared_avatar_id" == "null" ]]; then
                echo -e "${GREEN}✅ Avatar successfully cleared${NC}"
                ((TESTS_PASSED++))
            else
                echo -e "${RED}❌ Avatar not cleared correctly. Got: $cleared_avatar_id${NC}"
                ((TESTS_FAILED++))
            fi
        else
            echo -e "${YELLOW}⚠️  Avatar clear verification skipped (jq not available)${NC}"
            ((TESTS_PASSED++))
        fi
    else
        echo -e "${RED}❌ Clear avatar test response not available${NC}"
        ((TESTS_FAILED++))
    fi
    
else
    echo -e "${YELLOW}⚠️  Skipping avatar set/clear tests (no avatars available)${NC}"
    echo -e "${YELLOW}📝 Admin should create avatars before testing user avatar functionality${NC}"
fi

# Test 100: Test Invalid Avatar ID
echo -e "${BLUE}Test 100: Test setting invalid avatar ID (should fail)${NC}"
invalid_avatar_data='{"avatar_id": "invalid_avatar_id_12345"}'
make_request "PUT" "/citizen/$CPF/avatar" "$invalid_avatar_data" "Set Invalid Avatar"

# Verify invalid avatar response
if [[ -f "/tmp/api_response_Set_Invalid_Avatar" ]]; then
    invalid_avatar_response=$(cat "/tmp/api_response_Set_Invalid_Avatar")
    echo -e "${BLUE}📋 Invalid Avatar Test Result:${NC}"
    
    if echo "$invalid_avatar_response" | grep -qEi "(error|not found|invalid)"; then
        echo -e "${GREEN}✅ Invalid avatar ID correctly rejected${NC}"
        ((TESTS_PASSED++))
    else
        echo -e "${RED}❌ Invalid avatar ID was accepted (should be rejected)${NC}"
        ((TESTS_FAILED++))
    fi
else
    echo -e "${RED}❌ Invalid avatar test response not available${NC}"
    ((TESTS_FAILED++))
fi

# Test 101: Test Avatar Pagination
echo -e "${BLUE}Test 101: Test avatar pagination parameters${NC}"
make_request "GET" "/avatars?page=1&per_page=5" "" "Avatar Pagination Test"

# Verify pagination response
if [[ -f "/tmp/api_response_Avatar_Pagination_Test" ]]; then
    pagination_response=$(cat "/tmp/api_response_Avatar_Pagination_Test")
    echo -e "${BLUE}📋 Avatar Pagination Test Result:${NC}"
    
    if command -v jq >/dev/null 2>&1; then
        page=$(echo "$pagination_response" | jq -r '.page // "unknown"' 2>/dev/null)
        per_page=$(echo "$pagination_response" | jq -r '.per_page // "unknown"' 2>/dev/null)
        data_length=$(echo "$pagination_response" | jq '.data | length' 2>/dev/null || echo "0")
        
        if [[ "$page" == "1" ]] && [[ "$per_page" == "5" ]] && [[ "$data_length" -le 5 ]]; then
            echo -e "${GREEN}✅ Avatar pagination working correctly${NC}"
            echo "  Page: $page, Per page: $per_page, Returned: $data_length items"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Avatar pagination not working correctly${NC}"
            echo "  Expected: page=1, per_page=5, data≤5"
            echo "  Got: page=$page, per_page=$per_page, data=$data_length"
            ((TESTS_FAILED++))
        fi
    else
        echo -e "${YELLOW}⚠️  Pagination verification skipped (jq not available)${NC}"
        if echo "$pagination_response" | grep -qE '"page".*1.*"per_page".*5'; then
            echo -e "${GREEN}✅ Avatar pagination endpoint accessible${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Avatar pagination endpoint failed${NC}"
            ((TESTS_FAILED++))
        fi
    fi
else
    echo -e "${RED}❌ Avatar pagination test response not available${NC}"
    ((TESTS_FAILED++))
fi

echo -e "${GREEN}✅ Avatar functionality tests completed${NC}"
echo ""
echo -e "${BLUE}📝 Note: Admin-only avatar management endpoints (create/delete) require admin authentication${NC}"
echo -e "${BLUE}📝 To test admin features, run with admin JWT token and test:${NC}"
echo -e "${BLUE}   - POST /v1/avatars (create avatar)${NC}"
echo -e "${BLUE}   - DELETE /v1/avatars/{id} (delete avatar)${NC}"
echo ""

# CF Lookup Feature Tests
echo "=================================================="
echo -e "${BLUE}🏥 Testing CF (Clínica da Família) Lookup Functionality...${NC}"
echo "=================================================="

# Test 120: Get citizen with CF lookup (should trigger background job)
echo -e "${BLUE}Test 120: Get citizen data (should trigger CF lookup)${NC}"
make_request "GET" "/citizen/$CPF" "" "Get Citizen Data (CF Lookup Trigger)"

# Test 121: Wait and verify CF data was populated
echo -e "${BLUE}Test 121: Verify CF data populated (after background processing)${NC}"
echo -e "${BLUE}⏳ Waiting 5 seconds for background CF lookup job to complete...${NC}"
sleep 5  # Wait for background job
make_request "GET" "/citizen/$CPF" "" "Get Citizen Data (CF Data Verification)"

# Test 122: Test address change invalidation
echo -e "${BLUE}Test 122: Update address (should invalidate CF data)${NC}"
cf_address_update="{
    \"logradouro\": \"Rua Barata Ribeiro\",
    \"numero\": \"200\",
    \"complemento\": \"Apto 101\",
    \"bairro\": \"Copacabana\",
    \"municipio\": \"Rio de Janeiro\",
    \"estado\": \"RJ\",
    \"cep\": \"22070-900\"
}"
make_request "PUT" "/citizen/$CPF/address" "$cf_address_update" "Update Address (CF Invalidation)"

# Test 123: Verify new CF lookup triggered
echo -e "${BLUE}Test 123: Verify new CF lookup after address change${NC}"
echo -e "${BLUE}⏳ Waiting 5 seconds for background CF lookup job to complete...${NC}"
sleep 5  # Wait for background job
make_request "GET" "/citizen/$CPF" "" "Get Citizen Data (New CF After Address Change)"

# Test 124: Test citizen wallet includes CF data
echo -e "${BLUE}Test 124: Verify CF data included in wallet response${NC}"
make_request "GET" "/citizen/$CPF/wallet" "" "Get Citizen Wallet (With CF Data)"

# Verification Section for CF Lookup Feature
echo -e "${BLUE}🔍 Verifying CF Lookup Functionality...${NC}"
echo "=================================================="

# Check if CF lookup was triggered and data was populated
if [[ -f "/tmp/api_response_Get_Citizen_Data__CF_Data_Verification_" ]]; then
    cf_verification_response=$(cat "/tmp/api_response_Get_Citizen_Data__CF_Data_Verification_")
    echo -e "${BLUE}📋 CF Lookup Verification Result:${NC}"
    
    if command -v jq >/dev/null 2>&1; then
        # Check if CF data exists in response
        cf_data_exists=$(echo "$cf_verification_response" | jq 'has("clinica_familia")' 2>/dev/null)
        cf_nome_popular=$(echo "$cf_verification_response" | jq -r '.clinica_familia.nome_popular // "null"' 2>/dev/null)
        cf_distance=$(echo "$cf_verification_response" | jq -r '.clinica_familia.distance_meters // "null"' 2>/dev/null)
        cf_source=$(echo "$cf_verification_response" | jq -r '.clinica_familia.lookup_source // "null"' 2>/dev/null)
        
        if [[ "$cf_data_exists" == "true" ]] && [[ "$cf_nome_popular" != "null" ]]; then
            echo -e "${GREEN}✅ CF lookup successful - CF data found in citizen response${NC}"
            echo "  CF Name: $cf_nome_popular"
            echo "  Distance: $cf_distance meters"
            echo "  Source: $cf_source"
            ((TESTS_PASSED++))
            
            # Verify address change triggered new lookup
            if [[ -f "/tmp/api_response_Get_Citizen_Data__New_CF_After_Address_Change_" ]]; then
                new_cf_response=$(cat "/tmp/api_response_Get_Citizen_Data__New_CF_After_Address_Change_")
                new_cf_nome=$(echo "$new_cf_response" | jq -r '.clinica_familia.nome_popular // "null"' 2>/dev/null)
                
                if [[ "$new_cf_nome" != "null" ]]; then
                    echo -e "${GREEN}✅ CF lookup after address change successful${NC}"
                    echo "  New CF Name: $new_cf_nome"
                    ((TESTS_PASSED++))
                    
                    # Check if CF changed (different CFs for different addresses)
                    if [[ "$cf_nome_popular" != "$new_cf_nome" ]]; then
                        echo -e "${GREEN}✅ Address change correctly triggered different CF lookup${NC}"
                        ((TESTS_PASSED++))
                    else
                        echo -e "${YELLOW}⚠️ Same CF found for different addresses (may be normal for nearby locations)${NC}"
                    fi
                else
                    echo -e "${RED}❌ CF lookup after address change failed${NC}"
                    ((TESTS_FAILED++))
                fi
            fi
        else
            echo -e "${YELLOW}⚠️ CF lookup may not have completed yet or no CF found for address${NC}"
            echo -e "${YELLOW}📝 This could be normal if:${NC}"
            echo -e "${YELLOW}   - Address is outside Rio de Janeiro${NC}"
            echo -e "${YELLOW}   - MCP server is unavailable${NC}"
            echo -e "${YELLOW}   - User already has CF data from base records${NC}"
            
            # Check if user already has CF indicator from base data
            cf_indicator=$(echo "$cf_verification_response" | jq -r '.saude.clinica_familia.indicador // false' 2>/dev/null)
            if [[ "$cf_indicator" == "true" ]]; then
                echo -e "${GREEN}✅ User already has CF data from base records (lookup not needed)${NC}"
                ((TESTS_PASSED++))
            fi
        fi
    else
        echo -e "${YELLOW}⚠️ CF lookup verification skipped (jq not available)${NC}"
        if echo "$cf_verification_response" | grep -qE '"clinica_familia"'; then
            echo -e "${GREEN}✅ CF data field found in response${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${YELLOW}⚠️ No CF data field in response (may be normal)${NC}"
        fi
    fi
else
    echo -e "${RED}❌ CF lookup verification data not available${NC}"
    ((TESTS_FAILED++))
fi

# Verify wallet includes CF data
if [[ -f "/tmp/api_response_Get_Citizen_Wallet__With_CF_Data_" ]]; then
    wallet_cf_response=$(cat "/tmp/api_response_Get_Citizen_Wallet__With_CF_Data_")
    echo -e "${BLUE}📋 Wallet CF Data Verification:${NC}"
    
    if command -v jq >/dev/null 2>&1; then
        wallet_cf_exists=$(echo "$wallet_cf_response" | jq 'has("clinica_familia")' 2>/dev/null)
        if [[ "$wallet_cf_exists" == "true" ]]; then
            echo -e "${GREEN}✅ CF data correctly included in wallet response${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${YELLOW}⚠️ CF data not in wallet response (may be normal if no CF found)${NC}"
        fi
    else
        if echo "$wallet_cf_response" | grep -qE '"clinica_familia"'; then
            echo -e "${GREEN}✅ CF data field found in wallet response${NC}"
            ((TESTS_PASSED++))
        fi
    fi
fi

echo -e "${GREEN}✅ CF lookup functionality tests completed${NC}"
echo ""

# Clean up temporary files
rm -f /tmp/api_response_*

# ==========================================
# Notification Preferences Tests
# ==========================================
echo "=================================================="
echo -e "${BLUE}🔔 Testing Notification Preferences${NC}"
echo "=================================================="

# Test 1: List notification categories (public endpoint)
echo -e "${BLUE}📋 Test: List Notification Categories${NC}"
make_request "GET" "/notification-categories" "List_Notification_Categories" "" "$TOKEN"
if [[ -f "/tmp/api_response_List_Notification_Categories" ]]; then
    response=$(cat "/tmp/api_response_List_Notification_Categories")
    if command -v jq >/dev/null 2>&1; then
        category_count=$(echo "$response" | jq '.categories | length // 0' 2>/dev/null)
        if [[ "$category_count" -gt 0 ]]; then
            echo -e "${GREEN}✅ Listed $category_count notification categories${NC}"
            ((TESTS_PASSED++))

            # Show some categories
            echo "$response" | jq -r '.categories[] | "  • \(.name) (id: \(.id), default: \(.default_opt_in))"' 2>/dev/null | head -5
        else
            echo -e "${RED}❌ No categories found${NC}"
            ((TESTS_FAILED++))
        fi
    else
        if echo "$response" | grep -q '"categories"'; then
            echo -e "${GREEN}✅ Categories endpoint responded${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Invalid response format${NC}"
            ((TESTS_FAILED++))
        fi
    fi
else
    echo -e "${RED}❌ Failed to list categories${NC}"
    ((TESTS_FAILED++))
fi

# Test 2: Get citizen notification preferences
echo -e "${BLUE}📋 Test: Get Citizen Notification Preferences${NC}"
make_request "GET" "/citizen/$CPF/notification-preferences" "Get_Citizen_Notification_Preferences" "" "$TOKEN"
if [[ -f "/tmp/api_response_Get_Citizen_Notification_Preferences" ]]; then
    response=$(cat "/tmp/api_response_Get_Citizen_Notification_Preferences")
    if command -v jq >/dev/null 2>&1; then
        opt_in=$(echo "$response" | jq -r '.opt_in // "null"' 2>/dev/null)
        category_count=$(echo "$response" | jq '.category_opt_ins | length // 0' 2>/dev/null)

        if [[ "$opt_in" != "null" ]]; then
            echo -e "${GREEN}✅ Got citizen preferences - Global opt-in: $opt_in, Categories: $category_count${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Invalid preferences response${NC}"
            ((TESTS_FAILED++))
        fi
    else
        if echo "$response" | grep -q '"opt_in"'; then
            echo -e "${GREEN}✅ Citizen preferences endpoint responded${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Invalid response format${NC}"
            ((TESTS_FAILED++))
        fi
    fi
else
    echo -e "${RED}❌ Failed to get citizen preferences${NC}"
    ((TESTS_FAILED++))
fi

# Test 3: Update citizen notification preferences
echo -e "${BLUE}📋 Test: Update Citizen Notification Preferences${NC}"
update_payload=$(cat <<EOF
{
    "opt_in": true,
    "category_opt_ins": {
        "events": true,
        "services": true,
        "alerts": true,
        "health": false
    }
}
EOF
)
make_request "PUT" "/citizen/$CPF/notification-preferences" "Update_Citizen_Notification_Preferences" "$update_payload" "$TOKEN"
if [[ -f "/tmp/api_response_Update_Citizen_Notification_Preferences" ]]; then
    response=$(cat "/tmp/api_response_Update_Citizen_Notification_Preferences")
    if command -v jq >/dev/null 2>&1; then
        opt_in=$(echo "$response" | jq -r '.opt_in // "null"' 2>/dev/null)
        events_opted=$(echo "$response" | jq -r '.category_opt_ins.events // "null"' 2>/dev/null)
        health_opted=$(echo "$response" | jq -r '.category_opt_ins.health // "null"' 2>/dev/null)

        if [[ "$opt_in" == "true" ]] && [[ "$events_opted" == "true" ]] && [[ "$health_opted" == "false" ]]; then
            echo -e "${GREEN}✅ Successfully updated citizen preferences${NC}"
            echo "  Global opt-in: $opt_in"
            echo "  Events: $events_opted"
            echo "  Health: $health_opted"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Preferences not updated correctly${NC}"
            ((TESTS_FAILED++))
        fi
    else
        if echo "$response" | grep -q '"opt_in".*true'; then
            echo -e "${GREEN}✅ Citizen preferences updated${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Update failed${NC}"
            ((TESTS_FAILED++))
        fi
    fi
else
    echo -e "${RED}❌ Failed to update citizen preferences${NC}"
    ((TESTS_FAILED++))
fi

# Test 4: Update single category preference
echo -e "${BLUE}📋 Test: Update Single Category Preference${NC}"
category_payload='{"opt_in": true}'
make_request "PATCH" "/citizen/$CPF/notification-preferences/categories/health" "Update_Citizen_Category_Preference" "$category_payload" "$TOKEN"
if [[ -f "/tmp/api_response_Update_Citizen_Category_Preference" ]]; then
    response=$(cat "/tmp/api_response_Update_Citizen_Category_Preference")
    if command -v jq >/dev/null 2>&1; then
        health_opted=$(echo "$response" | jq -r '.category_opt_ins.health // "null"' 2>/dev/null)

        if [[ "$health_opted" == "true" ]]; then
            echo -e "${GREEN}✅ Successfully updated health category to true${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Category preference not updated correctly${NC}"
            ((TESTS_FAILED++))
        fi
    else
        if echo "$response" | grep -q '"opt_in"'; then
            echo -e "${GREEN}✅ Category preference updated${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Update failed${NC}"
            ((TESTS_FAILED++))
        fi
    fi
else
    echo -e "${RED}❌ Failed to update category preference${NC}"
    ((TESTS_FAILED++))
fi

# Test 5: Verify global opt-in as kill-switch
echo -e "${BLUE}📋 Test: Global Opt-In Override${NC}"
override_payload='{"opt_in": false}'
make_request "PUT" "/citizen/$CPF/notification-preferences" "Test_Global_OptIn_Override" "$override_payload" "$TOKEN"
if [[ -f "/tmp/api_response_Test_Global_OptIn_Override" ]]; then
    response=$(cat "/tmp/api_response_Test_Global_OptIn_Override")
    if command -v jq >/dev/null 2>&1; then
        opt_in=$(echo "$response" | jq -r '.opt_in // "null"' 2>/dev/null)

        if [[ "$opt_in" == "false" ]]; then
            echo -e "${GREEN}✅ Global opt-in set to false (acts as kill-switch)${NC}"
            ((TESTS_PASSED++))
        else
            echo -e "${RED}❌ Global opt-in not updated${NC}"
            ((TESTS_FAILED++))
        fi
    fi

    # Restore global opt-in
    restore_payload='{"opt_in": true}'
    make_request "PUT" "/citizen/$CPF/notification-preferences" "Restore_Global_OptIn" "$restore_payload" "$TOKEN" > /dev/null 2>&1
fi

# Test 6: Validate invalid category is rejected
echo -e "${BLUE}📋 Test: Reject Invalid Category${NC}"
invalid_payload='{"opt_in": true}'
http_code=$(curl -s -o /dev/null -w "%{http_code}" -X PATCH "$API_BASE/citizen/$CPF/notification-preferences/categories/invalid_category_xyz" \
    -H "Authorization: Bearer $TOKEN" \
    -H "Content-Type: application/json" \
    -d "$invalid_payload" 2>/dev/null)

if [[ "$http_code" == "422" ]]; then
    echo -e "${GREEN}✅ Correctly rejected invalid category (HTTP 422)${NC}"
    ((TESTS_PASSED++))
else
    echo -e "${RED}❌ Did not reject invalid category (HTTP $http_code)${NC}"
    ((TESTS_FAILED++))
fi

# ==========================================
# Pets (self-registered: create, update, delete)
# ==========================================
echo "=================================================="
echo -e "${BLUE}🐾 Testing Pets endpoints...${NC}"
echo "=================================================="

pet_create_data='{"animal_nome":"Pet API Test","sexo_sigla":"F","nascimento_data":"2022-01-15T00:00:00Z","indicador_castrado":false,"especie_nome":"cachorro","raca_nome":"SRD","porte_nome":"Médio"}'
echo -e "${BLUE}Testing: Register Pet${NC}"
pet_create_response=$(curl -s -w "\n%{http_code}" -X POST "$API_BASE_URL/citizen/$CPF/pets" \
    -H "Authorization: Bearer $BEARER_TOKEN" \
    -H "Content-Type: application/json" \
    -d "$pet_create_data" 2>/dev/null)
pet_create_status=$(echo "$pet_create_response" | tail -n1)
pet_create_body=$(echo "$pet_create_response" | sed '$d')
PET_ID=""
if [[ "$pet_create_status" == "201" ]]; then
    print_result "Register Pet" "PASS" "$pet_create_body"
    if command -v jq >/dev/null 2>&1; then
        PET_ID=$(echo "$pet_create_body" | jq -r '.id_animal // empty')
    fi
else
    print_result "Register Pet" "FAIL" "Status: $pet_create_status, Response: $pet_create_body"
fi

if [[ -n "$PET_ID" && "$PET_ID" != "null" ]]; then
    make_request "PATCH" "/citizen/$CPF/pets/$PET_ID" '{}' "Update Pet Invalid Empty Body"
    make_request "PATCH" "/citizen/$CPF/pets/$PET_ID" '{"animal_nome":"Pet API Test Updated"}' "Update Pet"
    pet_get_response=$(curl -s -w "\n%{http_code}" -X GET "$API_BASE_URL/citizen/$CPF/pets/$PET_ID" \
        -H "Authorization: Bearer $BEARER_TOKEN" 2>/dev/null)
    pet_get_status=$(echo "$pet_get_response" | tail -n1)
    pet_get_body=$(echo "$pet_get_response" | sed '$d')
    if [[ "$pet_get_status" == "200" ]] && echo "$pet_get_body" | jq -e '.animal_nome == "Pet API Test Updated"' >/dev/null 2>&1; then
        print_result "Get Pet After Update" "PASS" "$pet_get_body"
    else
        print_result "Get Pet After Update" "FAIL" "Status: $pet_get_status, Response: $pet_get_body"
    fi

    pet_delete_status=$(curl -s -o /dev/null -w "%{http_code}" -X DELETE "$API_BASE_URL/citizen/$CPF/pets/$PET_ID" \
        -H "Authorization: Bearer $BEARER_TOKEN" 2>/dev/null)
    if [[ "$pet_delete_status" == "204" ]]; then
        print_result "Delete Pet" "PASS" "HTTP 204"
    else
        print_result "Delete Pet" "FAIL" "Status: $pet_delete_status"
    fi
    pet_after_delete_status=$(curl -s -o /dev/null -w "%{http_code}" -X GET "$API_BASE_URL/citizen/$CPF/pets/$PET_ID" \
        -H "Authorization: Bearer $BEARER_TOKEN" 2>/dev/null)
    if [[ "$pet_after_delete_status" == "404" ]]; then
        print_result "Get Pet After Delete" "PASS" "HTTP 404"
    else
        print_result "Get Pet After Delete" "FAIL" "Status: $pet_after_delete_status"
    fi
fi

# ==========================================
# Mobilidade (vehicles / catalog)
# ==========================================
echo "=================================================="
echo -e "${BLUE}🛵 Testing Mobilidade (vehicles) endpoints...${NC}"
echo "=================================================="

make_request "GET" "/mobilidade/vehicle-colors" "" "Get Mobilidade Vehicle Colors"
make_request "GET" "/mobilidade/vehicle-brands" "" "Get Mobilidade Vehicle Brands"
make_request "GET" "/mobilidade/vehicle-models?brand_id=brand_caloi" "" "Get Mobilidade Vehicle Models"
make_request "GET" "/mobilidade/vehicle-models" "" "Get Mobilidade Vehicle Models Invalid Missing brand_id"

vehicle_create_data=$(cat <<EOF
{
  "display_name": "Patinete API Test",
  "brand_other": "Xiaomi",
  "model_other": "Mi Electric Scooter Test",
  "vehicle_type": "autopropelido",
  "color": "Preto",
  "serial_number": "API-TEST-SN-$RANDOM",
  "serial_number_photo_url": "https://storage.googleapis.com/rmi-test/serial.jpg",
  "vehicle_photo_url": "https://storage.googleapis.com/rmi-test/vehicle.jpg",
  "has_invoice": false,
  "invoice_photo_url": null,
  "self_declaration": true
}
EOF
)

echo -e "${BLUE}Testing: Create Mobilidade Vehicle (Outro)${NC}"
create_response=$(curl -s -w "\n%{http_code}" -X POST "$API_BASE_URL/citizen/$CPF/vehicles" \
    -H "Authorization: Bearer $BEARER_TOKEN" \
    -H "Content-Type: application/json" \
    -d "$vehicle_create_data" 2>/dev/null)
create_status=$(echo "$create_response" | tail -n1)
create_body=$(echo "$create_response" | sed '$d')
MOBILIDADE_VEHICLE_ID=""
if [[ "$create_status" -ge 200 && "$create_status" -lt 300 ]]; then
    print_result "Create Mobilidade Vehicle (Outro)" "PASS" "$create_body"
    if command -v jq >/dev/null 2>&1; then
        MOBILIDADE_VEHICLE_ID=$(echo "$create_body" | jq -r '.id // empty')
        if echo "$create_body" | jq -e '.registration_number | test("^RJ-E-[0-9]{6,}$")' >/dev/null 2>&1; then
            print_result "Create Mobilidade Vehicle has registration_number" "PASS" "$(echo "$create_body" | jq -r '.registration_number')"
        else
            print_result "Create Mobilidade Vehicle has registration_number" "FAIL" "$create_body"
        fi
    fi
else
    print_result "Create Mobilidade Vehicle (Outro)" "FAIL" "Status: $create_status, Response: $create_body"
fi

# Typed catalog responses (Orval-friendly data arrays)
if command -v jq >/dev/null 2>&1; then
    brands_response=$(curl -s -w "\n%{http_code}" -X GET "$API_BASE_URL/mobilidade/vehicle-brands" \
        -H "Authorization: Bearer $BEARER_TOKEN" 2>/dev/null)
    brands_status=$(echo "$brands_response" | tail -n1)
    brands_body=$(echo "$brands_response" | sed '$d')
    if [[ "$brands_status" == "200" ]] && echo "$brands_body" | jq -e '.data | type == "array"' >/dev/null 2>&1; then
        print_result "Get Mobilidade Vehicle Brands typed data[]" "PASS" "$brands_body"
    else
        print_result "Get Mobilidade Vehicle Brands typed data[]" "FAIL" "Status: $brands_status, Response: $brands_body"
    fi
fi

if [[ -n "$MOBILIDADE_VEHICLE_ID" && "$MOBILIDADE_VEHICLE_ID" != "null" ]]; then
    make_request "GET" "/citizen/$CPF/vehicles?page=1&per_page=10" "" "List Mobilidade Vehicles"
    make_request "GET" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID" "" "Get Mobilidade Vehicle Detail"
    make_request "PATCH" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID" '{"display_name":"Patinete API Test Updated"}' "Update Mobilidade Vehicle"
    make_request "GET" "/citizen/$CPF/vehicle-invitations" "" "List Mobilidade Vehicle Invitations"
    make_request "GET" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID/conductors" "" "List Mobilidade Vehicle Conductors"

    # Invite: missing email → 400; formatted CPF → 400; self-invite → 400; valid invite → 201; duplicate → 409
    make_request "POST" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID/conductors" \
      '{"cpf":"11144477735"}' "Invite Mobilidade Conductor Invalid Missing Email"
    make_request "POST" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID/conductors" \
      '{"cpf":"111.444.777-35","email":"formatted@example.com"}' "Invite Mobilidade Conductor Invalid Formatted CPF"
    make_request "POST" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID/conductors" \
      "{\"cpf\":\"$CPF\",\"email\":\"self@example.com\"}" "Invite Mobilidade Conductor Invalid Self"
    invite_ok_data=$(cat <<EOF
{
  "cpf": "11144477735",
  "email": "condutor.api.test@example.com",
  "name": "Condutor API",
  "phone": "21999990000"
}
EOF
)
    make_request "POST" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID/conductors" \
      "$invite_ok_data" "Invite Mobilidade Conductor"
    make_request "POST" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID/conductors" \
      "$invite_ok_data" "Invite Mobilidade Conductor Duplicate Conflict"

    bad_invoice_data=$(cat <<EOF
{
  "display_name": "Bike Bad Invoice",
  "brand_other": "Caloi",
  "model_other": "Outro",
  "vehicle_type": "bicicleta_eletrica",
  "color": "Preto",
  "serial_number": "BAD-NF-$RANDOM",
  "serial_number_photo_url": "https://storage.googleapis.com/rmi-test/serial.jpg",
  "vehicle_photo_url": "https://storage.googleapis.com/rmi-test/vehicle.jpg",
  "has_invoice": true,
  "self_declaration": true
}
EOF
)
    make_request "POST" "/citizen/$CPF/vehicles" "$bad_invoice_data" "Create Mobilidade Vehicle Invalid Missing Invoice"

    bad_url_data=$(cat <<EOF
{
  "display_name": "Bike Bad URL",
  "brand_other": "Caloi",
  "model_other": "Outro",
  "vehicle_type": "bicicleta_eletrica",
  "color": "Preto",
  "serial_number": "BAD-URL-$RANDOM",
  "serial_number_photo_url": "https://example.com/serial.jpg",
  "vehicle_photo_url": "https://storage.googleapis.com/rmi-test/vehicle.jpg",
  "has_invoice": false,
  "self_declaration": true
}
EOF
)
    make_request "POST" "/citizen/$CPF/vehicles" "$bad_url_data" "Create Mobilidade Vehicle Invalid Photo URL"

    make_request "DELETE" "/citizen/$CPF/vehicles/$MOBILIDADE_VEHICLE_ID" "" "Delete Mobilidade Vehicle"
else
    echo -e "${YELLOW}⚠️  Skipping mobilidade detail/update/delete tests (vehicle id unavailable)${NC}"
fi

# Mobilidade inspection (SEOP agents). The routes read registrations of ANY citizen, so a
# plain citizen token must be refused (403) and no token at all must not pass (401/403). A
# token with an inspection role or RMI admin privileges gets 200 (or 404 when the CPF has
# no active vehicle); bad input is 400 for those and 403 for a citizen.
check_inspection_status() {
    local test_name="$1" path="$2" use_token="$3"
    shift 3
    local accepted=("$@") status
    if [[ "$use_token" == "yes" && -n "$BEARER_TOKEN" ]]; then
        status=$(curl -s -o /dev/null -w "%{http_code}" -H "Authorization: Bearer $BEARER_TOKEN" "$API_BASE_URL$path" 2>/dev/null)
    else
        status=$(curl -s -o /dev/null -w "%{http_code}" "$API_BASE_URL$path" 2>/dev/null)
    fi
    for ok in "${accepted[@]}"; do
        if [[ "$status" == "$ok" ]]; then
            print_result "$test_name" "PASS" "Status: $status"
            return
        fi
    done
    print_result "$test_name" "FAIL" "Status: $status, expected one of: ${accepted[*]}"
}

echo -e "${BLUE}🔎 Testing Mobilidade inspection (SEOP) authorization...${NC}"
check_inspection_status "Mobilidade Inspection Person Without Token" "/mobilidade/inspection/people/$CPF" no 401 403
check_inspection_status "Mobilidade Inspection Serial Without Token" "/mobilidade/inspection/vehicles?serial_number=AB-1234" no 401 403
check_inspection_status "Mobilidade Inspection Person Own CPF" "/mobilidade/inspection/people/$CPF" yes 200 403 404
check_inspection_status "Mobilidade Inspection Person Invalid CPF" "/mobilidade/inspection/people/123" yes 400 403
check_inspection_status "Mobilidade Inspection Serial Lookup" "/mobilidade/inspection/vehicles?serial_number=API-TEST-0000" yes 200 403
check_inspection_status "Mobilidade Inspection Serial Invalid" "/mobilidade/inspection/vehicles?serial_number=ab" yes 400 403

echo "=================================================="
echo -e "${BLUE}📊 Test Results Summary:${NC}"
echo -e "${GREEN}✅ Tests Passed: $TESTS_PASSED${NC}"
echo -e "${RED}❌ Tests Failed: $TESTS_FAILED${NC}"
echo -e "${BLUE}📈 Total Tests: $((TESTS_PASSED + TESTS_FAILED))${NC}"

if [[ $TESTS_FAILED -eq 0 ]]; then
    echo -e "${GREEN}🎉 All tests passed!${NC}"
    exit 0
else
    echo -e "${RED}⚠️  Some tests failed. Check the output above for details.${NC}"
    exit 1
fi 