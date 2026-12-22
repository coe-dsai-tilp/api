import json, base64, os, urllib.request, urllib.parse, urllib.error
import time

KC = os.environ.get('KEYCLOAK_URL', 'http://localhost:8081').rstrip('/')
USERNAME = os.environ.get('KEYCLOAK_USERNAME')
PASSWORD = os.environ.get('KEYCLOAK_PASSWORD')
if not USERNAME or not PASSWORD:
    raise SystemExit('Set KEYCLOAK_USERNAME and KEYCLOAK_PASSWORD in the environment.')
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

def call(method, path, body=None, token=None, form=False):
    data=None; headers={}
    if body is not None:
        if form: data=urllib.parse.urlencode(body).encode(); headers['Content-Type']='application/x-www-form-urlencoded'
        else: data=json.dumps(body).encode(); headers['Content-Type']='application/json'
    if token: headers['Authorization']='Bearer '+token
    req=urllib.request.Request(KC+path, method=method, data=data, headers=headers)
    try:
        with opener.open(req) as r: return r.status, r.read().decode()
    except urllib.error.HTTPError as e: return e.code, e.read().decode()

st, tok_str = call('POST', '/realms/commons/protocol/openid-connect/token',
    {'grant_type':'password','client_id':os.environ.get('KEYCLOAK_CLIENT_ID', 'commons-web'),'username':USERNAME,'password':PASSWORD,'scope':'openid'}, form=True)
if st != 200:
    raise SystemExit(f'Keycloak token request failed with HTTP {st}: {tok_str[:500]}')
tok = json.loads(tok_str)
payload = tok['access_token'].split('.')[1]
payload += '=' * (-len(payload) % 4)
claims = json.loads(base64.urlsafe_b64decode(payload))
print('iat:', claims.get('iat'), 'exp:', claims.get('exp'), 'time now:', int(time.time()))
print('Token claims:', json.dumps(claims, indent=2)[:200])

output = os.environ.get('TOKEN_OUTPUT')
if output:
    with open(output, 'w', encoding='utf-8') as f:
        f.write(tok['access_token'])
    print(f'Token saved to {output}')
