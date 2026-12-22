import json, base64, time

with open('C:/Users/Sahil goyal/AppData/Local/Temp/opencode/kc_token_immediate.txt', 'r') as f:
    token = f.read().strip()

parts = token.split('.')
header = json.loads(base64.urlsafe_b64decode(parts[0] + '=='))
print("Header:", json.dumps(header, indent=2))

payload = json.loads(base64.urlsafe_b64decode(parts[1] + '=='))
print("\nPayload claims:")
for k, v in payload.items():
    print(f"  {k}: {v!r}")

if 'exp' in payload:
    exp = payload['exp']
    print(f"\nexp type: {type(exp).__name__}, value: {exp}")
    print(f"current time: {int(time.time())}")
    print(f"exp > now: {exp > time.time()}")

aud = payload.get('aud', '')
if isinstance(aud, list):
    print(f"\naud is list: {aud}, contains 'commons-api': {'commons-api' in aud}")
else:
    print(f"\naud is: {aud!r}")
